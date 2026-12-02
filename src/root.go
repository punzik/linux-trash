package main

import "syscall"

// The two protections FR-4 puts in front of the operand checks of FR-21..FR-29: the
// '/' failsafe of --preserve-root, and the mount-point refusal of --preserve-root=all.
// Both refuse the operand rather than skip part of it: a whole-tree rename has no
// partial form, which is the reason X-3 and X-4 exist at all.

// devIno is what answers "is this the same directory" independently of the spelling used
// to reach it — the same pair gnulib keeps in struct dev_ino, and for the same reason: a
// path comparison answers the question about the text, not about the directory.
type devIno struct {
	dev uint64
	ino uint64
}

// slashDevIno is the identity of '/' (gl/lib/root-dev-ino.h: get_root_dev_ino). It is
// taken with lstat because it is compared against an lstat of the operand: that is what
// makes a bind mount of '/' answer "the same directory" while a symlink to '/' does not
// (FR-33 says the last component is never followed, and the failsafe follows it here too).
func slashDevIno() (devIno, error) {
	st, err := lstatPath("/")
	if err != nil {
		return devIno{}, err
	}
	return devIno{dev: st.Dev, ino: st.Ino}, nil
}

// checkPolicy is the per-run set of options the operand checks consult. It exists because
// the list outgrew positional booleans: checkOperand took (allowMounted, oneFileSystem),
// FR-4 adds three more questions, and a call site reading checkOperand(arg, view, false,
// true) says nothing about which check that true turns on.
type checkPolicy struct {
	allowMounted  bool // --allow-mounted-subtrees (FR-29)
	oneFileSystem bool // --one-file-system, which only rewords that refusal (FR-15)
	recursive     bool // -r: neither FR-4 protection exists without it
	preserveAll   bool // --preserve-root=all (FR-4)

	// slash is the identity of '/', and nil means the failsafe is off — no -r, or
	// --no-preserve-root. The second case keeps the refusal of FR-23 and drops the pair of
	// lines that offers to switch a failsafe off, because at trash there is no failsafe the
	// flag switches off (X-5, X-26).
	slash *devIno
}

// rootRefusal is a refusal FR-4 prints as two prefixed lines. rm prints each pair with
// two error() calls, so both lines carry the program name; see multiDiag for why that
// rules out one message with a newline in it.
type rootRefusal struct {
	lines []string
}

func (e *rootRefusal) Error() string { return e.lines[0] }

// diagnostics is the multiDiag half of rootRefusal: the operand loop prints every line,
// while Error() stays the single-line form for anyone who only names the failure.
func (e *rootRefusal) diagnostics() []string { return e.lines }

// newPreserveRootRefusal is the failsafe pair of FR-4, worded as gl/lib/root-dev-ino.h
// words it.
//
// The (same as '/') suffix is decided by the text of the operand, because that is what rm
// compares: streq (ent->fts_path, "/"). fts prints the argument as it was typed —
// `rm --preserve-root=all -r //nix/store` says '//nix/store' — so `trash -r //` gets the
// suffix here as `rm -r //` gets it there.
func newPreserveRootRefusal(arg string) *rootRefusal {
	first := "it is dangerous to operate recursively on " + quoteName(arg)
	if arg != "/" {
		first += " (same as " + quoteName("/") + ")"
	}
	return &rootRefusal{lines: []string{
		first,
		"use --no-preserve-root to override this failsafe",
	}}
}

// newPreserveAllRefusal is the mount-point pair of remove.c:510-516. The text is rm's and
// so is the exit code: the branch returns RM_ERROR, which the measured run confirms is 1
// (docs/stage2.md, the 2d measurements (§6), case 1), so unlike X-3 there is no difference
// recorded here — only the
// nested case, which is X-4.
func newPreserveAllRefusal(arg string) *rootRefusal {
	return &rootRefusal{lines: []string{
		"skipping " + quoteName(arg) + ", since it's on a different device",
		"and --preserve-root=all is in effect",
	}}
}

// enableRootFailsafe fills in the identity of '/' that the failsafe of FR-4 compares
// operands against.
//
// It is computed once per run and only when it can matter: rm does the same
// (rm.c:366-372, "if (x.recursive && preserve_root)"), and the two conditions mean the
// same thing here — without -r the failsafe has nothing to guard, and --no-preserve-root
// leaves the run with the refusal of FR-23 instead of the pair of lines (X-5, X-26).
//
// A '/' that cannot be stat'ed ends the run before its first question, the way rm ends it
// at the same place: continuing would mean a recursive run with no protection on '/', and
// the exit code of a failed stat is 1 either way.
func (s *runState) enableRootFailsafe() error {
	if !s.o.recursive || !s.o.preserveRoot {
		return nil
	}
	di, err := slashDevIno()
	if err != nil {
		return newBareError("failed to get attributes of %s: %s",
			quoteName("/"), errnoReason(errnoOf(err)))
	}
	s.pol.slash = &di
	return nil
}

// checkSlashFailsafe is the '/' half of FR-4: an operand that resolves to '/' is refused
// with the pair of lines, and only for a recursive run — without -r rm never reaches the
// check either (the non-recursive branch of its directory case answers first), and the
// same is true here.
//
// It runs before FR-23 because '/' is also a filesystem root, and AC-7 wants the pair of
// lines for the recursive run the failsafe exists for. FR-22 stays in front of both: the
// answer about the filesystem type needs no evidence about devices, and it explains the
// refusal of /proc or /sys better than "different device" does. The boundary with FR-23
// for every other case — a section root that is not '/', '/' without -r, '/' after
// --no-preserve-root — is X-26.
func checkSlashFailsafe(arg string, ref *operandRef, pol checkPolicy) error {
	if pol.slash == nil || !pol.recursive {
		return nil
	}
	if ref.st.Dev == pol.slash.dev && ref.st.Ino == pol.slash.ino {
		return newPreserveRootRefusal(arg)
	}
	return nil
}

// checkPreserveRootAll is --preserve-root=all: the operand is refused when it sits on a
// different device than the directory above it, which is what a mount point is.
//
// Only a directory can be one, and only with -r. rm keeps this check inside the recursive
// branch of its directory case (remove.c:462-520), so `rm --preserve-root=all <dir>`
// answers "Is a directory" and `rm --preserve-root=all <file>` removes the file without
// saying anything about devices (measured: docs/stage2.md, the 2d measurements (§6), cases
// 4 and 5). A symlink is neither a
// directory nor anything rm looks at, so it is out for the same reason.
//
// The parent is the containing directory the checks already hold open: splitOperand put
// it into ref.dirFD, so for `/nix/store/foo` that descriptor is `/nix/store` and the
// comparison is between the operand and the directory above it — the same pair rm builds
// with lstat(xname + "/..") (remove.c:491). Reading it from the descriptor means no second
// path lookup to race with a rename (FR-33), and no `..` step: `fstatAt(dirFD, "..")` would
// stat the directory *above* the parent and refuse every operand that sits one level
// inside a mount point (round 2 of the 2d review found exactly that).
//
// One spelling has no containing directory: the operand `/` opens `/` itself and keeps it
// as dirFD, so the comparison is between `/` and `/`, answers "same device", and lets the
// operand fall through to whatever FR-23 says. That is the case the comment at
// remove.c:486 means by "This doesn't handle '/'": '/' is guarded by the failsafe above,
// not by this one.
func checkPreserveRootAll(arg string, ref *operandRef, pol checkPolicy) error {
	if !pol.preserveAll || !pol.recursive {
		return nil
	}
	if ref.st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return nil
	}
	parent, err := fstatFD(ref.dirFD)
	if err != nil {
		// The descriptor is one we opened ourselves, so this is not a race with the
		// filesystem; it is EBADF, which means the checks are broken. Neither refusing nor
		// passing on nothing would be this check's answer, so the operand is refused with
		// what the kernel said instead — the same shape FR-23 uses when it cannot stat the
		// filesystem root.
		return &operandError{arg: arg, errno: errnoOf(err), reason: "cannot read the parent directory"}
	}
	if ref.st.Dev != parent.Dev {
		return newPreserveAllRefusal(arg)
	}
	return nil
}
