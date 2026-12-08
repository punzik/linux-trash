package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// What may be moved at all (FR-5, FR-21..FR-24, FR-29). This file answers that
// question and nothing else: it opens, stats and compares, and never creates, renames
// or writes. The move engine gets a fully formed reason for every refusal, so it does
// not have to know which check produced it, and the order of the checks is fixed here
// rather than in the engine because it is user visible: when an operand is a
// pseudo-filesystem *and* has mounts inside, the message the user reads depends on
// which of the two ran first.
//
// The parent directory is opened once for both the checks and the rename, so
// replacing a path component cannot redirect the operation to another parent.
// A second descriptor pins the checked inode: without it the inode could be freed
// and its number reused, and an fstat by name would then match an unrelated object.
// That is what makes the dev/ino re-check before the rename mean something.
//
// Two limitations are deliberate, because both would otherwise be discovered by a user
// in the field:
//
//   - the canonical directory path comes from readlink("/proc/self/fd/<n>"). Without
//     /proc the path is built with filepath.Abs, which does not resolve symbolic
//     links; the trash root is still right, because that lookup falls back to st_dev
//     (FR-20), but a `src` in the journal can then name a path through a symlink;
//   - FR-29 sees nested mounts only through the mount table, and there is no
//     fallback: walking the subtree to look for mount points is exactly what NFR-2
//     forbids. Without /proc the check is skipped and the operand is moved.

// fsView is one invocation's copy of the mount table, so that a run with many operands
// reads /proc/self/mountinfo once instead of once per operand.
type fsView struct {
	entries []mountEntry
	err     error
	// stderr is where the D4-4 fallback warning goes, once per invocation; a view
	// built without it stays silent (test fixtures that build one directly).
	stderr io.Writer
	warned bool
}

// newFSView takes the writer the fallback warning goes to; the variadic shape keeps
// the call sites that do not warn the way they were (the precedent is
// appendJournalRecord's optional reason).
func newFSView(stderr ...io.Writer) *fsView {
	entries, err := readMountTable(mountinfoPath())
	v := &fsView{entries: entries, err: err}
	if len(stderr) > 0 {
		v.stderr = stderr[0]
	}
	return v
}

// rootOf is fsRootOf against the cached table. fsRootOf keeps the same order and rules
// as the one-call entry point for callers that do not have a view.
func (v *fsView) rootOf(path string) (fsRootSelection, error) {
	if err := checkCanonicalPath(path); err != nil {
		return fsRootSelection{}, err
	}
	if v.err == nil && len(v.entries) > 0 {
		if e, err := fsRootFor(path, v.entries); err == nil {
			return fsRootSelection{root: e.mountPoint, dev: e.dev, source: rootFromMountinfo, entry: e}, nil
		}
	}
	// The FR-20 fallback. The table's own error is left out of the message here:
	// fsRootOf keeps it for the one-shot case, and on this path it would be repeated
	// once per operand.
	//
	// D4-4: an unusable table changes the chosen root to the one the device rule
	// names, and a silent fallback chooses someone else's basket without the user
	// knowing — so the invocation says so, once. A table that was read but does not
	// cover the path is not the case this warns about: the table answered, the
	// answer simply did not name a mount point, and the device rule is the next
	// witness rather than a substitute for a broken one.
	if (v.err != nil || len(v.entries) == 0) && v.stderr != nil && !v.warned {
		v.warned = true
		diagf(v.stderr, "warning: mount table unreadable, falling back to device rules")
	}
	root, dev, devErr := fsRootByDeviceWithDev(path)
	if devErr != nil {
		return fsRootSelection{}, devErr
	}
	return fsRootSelection{root: root, dev: dev, source: rootFromDevice}, nil
}

// travelsInside is FR-29: the mount points strictly inside path. A table that could
// not be read means the check cannot run at all, which the caller must not read as
// "nothing is mounted inside" (see the file comment).
func (v *fsView) travelsInside(path string) ([]mountEntry, error) {
	if v.err != nil || len(v.entries) == 0 {
		return nil, v.err
	}
	return mountedInside(path, v.entries)
}

// operandRef is one operand that passed every check, with everything the engine needs
// already measured. The zero value is not usable.
type operandRef struct {
	// arg is the operand as the user typed it: messages quote that (FR-6), while
	// path is what the journal records (FR-41).
	arg  string
	dir  string // canonical absolute path of the containing directory
	name string // the last component, exactly as given (FR-41: not resolved)
	path string // dir + "/" + name: the object itself

	dirFD    int            // containing directory, also olddirfd of the rename
	objectFD int            // pins the checked inode; -1 when dirFD is the operand itself
	st       syscall.Stat_t // identity of the object, never of what a symlink points at
	root     fsRootSelection

	// travels lists the mounts that move with the operand once the user accepted the
	// risk with --allow-mounted-subtrees (FR-29).
	travels []mountEntry
}

// close releases the descriptors. Each one is opened as -1 or a real descriptor:
// fd 0 is stdin, and an engine that closes a ref it never opened would take stdin
// away from the prompts of FR-13 and hand the kernel a reusable descriptor.
func (r *operandRef) close() {
	if r.objectFD >= 0 {
		closeFD(r.objectFD)
		r.objectFD = -1
	}
	if r.dirFD >= 0 {
		closeFD(r.dirFD)
		r.dirFD = -1
	}
}

// refusalKind picks the message shape. The two are not interchangeable: FR-5's
// diagnostic is not a "cannot move" line, and the corpus pins rm's own wording.
type refusalKind int

const (
	refusalMove refusalKind = iota // trash: cannot move '<arg>': <reason>
	refusalDots                    // trash: refusing to remove '.' or '..' directory: skipping '<arg>'
	// A third kind lived here until 1c3: an operand that FR-13 would have asked about
	// was refused with the build-stage message. The questions exist now, so the shape of
	// that refusal has no caller, and an unused refusal kind is one a later stage could
	// reach by accident.
)

// operandError is one refused operand. The engine prints it and decides whether -f
// hides it (FR-8), which is why the errno and the "there is nothing there" flag
// travel with it instead of being formatted away here.
type operandError struct {
	arg     string
	reason  string // the text after the prefix; empty when errno carries the reason
	errno   syscall.Errno
	missing bool // lstat said ENOENT or ENOTDIR, which is what -f is about (FR-8)
	kind    refusalKind
	// moveRefused marks an errno that is the answer to the *operation* rather than an
	// answer about the operand: an EINVAL from a rename is the filesystem refusing the
	// non-replacing rename (X-13), not "there was nothing here", and -f must not hide it
	// (FR-8, rev.16).
	moveRefused bool
}

func (e *operandError) Error() string {
	if e.kind == refusalDots {
		return fmt.Sprintf("refusing to remove '.' or '..' directory: skipping %s", quoteName(e.arg))
	}
	reason := e.reason
	if reason == "" {
		// The kernel's reason, in the case the C library uses, because that is the
		// text FR-6 and the oracle print ("Permission denied").
		reason = errnoReason(e.errno)
	}
	return fmt.Sprintf("cannot move %s: %s", quoteName(e.arg), reason)
}

// Unwrap lets errors.Is find the errno, so the -f rule of FR-8 and any later
// comparison read one value instead of matching message text.
func (e *operandError) Unwrap() error {
	if e.errno == 0 {
		return nil
	}
	return e.errno
}

// hiddenByForce is the FR-8 rule, transcribed from remove.c:346-350 and 405-414:
// ignore_missing_files hides the errors that mean "there was nothing to remove",
// including EROFS when the object really is absent on a read-only filesystem. It hides
// nothing else: "Is a directory" stays an error with -f (the corpus case
// dir-force-no-r pins exactly that).
//
// The list answers one question — "was there anything here?" — so an errno whose
// answer is about the operation instead of the operand is not in it (FR-8, rev.16).
// In `rm` that distinction did not exist: the only destructive call there is unlink,
// and every errno of it answers the question about the object.
func (e *operandError) hiddenByForce() bool {
	if e.moveRefused {
		return false
	}
	switch e.errno {
	case syscall.ENOENT, syscall.ENOTDIR, syscall.EILSEQ, syscall.EINVAL:
		return true
	case syscall.EROFS:
		return e.missing
	}
	return false
}

// checkOperand runs the checks of substage 1c1 and FR-4 in their fixed order and returns
// what the engine needs. pol is the per-run set of options these checks consult
// (checkPolicy): --allow-mounted-subtrees and --one-file-system for FR-29, -r and the two
// --preserve-root questions for FR-4.
//
// The order, and why:
//
//  1. FR-5  "." and ".." as the last component — refused before anything is opened,
//     whatever is behind them;
//  2. open the containing directory and pin/stat the object itself (FR-33);
//  3. FR-22 pseudo-filesystem — the answer that needs no writes and explains a
//     "read-only file system" that would otherwise come from the rename;
//  4. FR-4  the operand resolves to '/' and the run recurses — the failsafe pair, which
//     FR-23 would otherwise answer with `filesystem root` (AC-7);
//  5. FR-4  --preserve-root=all and the operand is a mount point — the `skipping` pair,
//     which FR-23 would otherwise answer the same way;
//  6. FR-23 the operand is a filesystem root;
//  7. FR-24 the operand is inside a basket;
//  8. FR-29 mounts inside the operand;
//  9. FR-21 the object and the chosen root are on different devices.
//
// On any refusal the descriptor is closed and the returned operandRef must not be
// used.
func checkOperand(arg string, view *fsView, pol checkPolicy) (operandRef, error) {
	ref := operandRef{arg: arg, dirFD: -1, objectFD: -1}

	// An empty operand names nothing. Answering it with the process working
	// directory would be worse than an error: splitOperand gives (".", ""), the
	// empty final component means "the directory itself", and every check below
	// would then describe the cwd instead of the operand. rm asks the kernel and
	// gets ENOENT (§8: skip the operand, exit 1, and with -f exit 0 in silence), so
	// that is the answer here, before a single open.
	if arg == "" {
		return ref, &operandError{arg: arg, errno: syscall.ENOENT, missing: true}
	}

	if name := lastComponent(arg); name == "." || name == ".." {
		return ref, &operandError{arg: arg, kind: refusalDots}
	}

	dirArg, name := splitOperand(arg)
	// Search, not read: see openatDirSearch. A parent the user may not list is still a
	// parent a known name can be moved out of, which is what rm does too (FR-1).
	dirFD, err := openatDirSearch(atFDCWD, dirArg)
	if err != nil {
		// ENOENT here means a component of the *directory* part is missing, which is
		// the same "nothing to move" answer as a missing last component: FR-8 keys on
		// the errno, and ENOTDIR/ENOENT are both in its list.
		return ref, &operandError{arg: arg, errno: errnoOf(err),
			missing: errnoOf(err) == syscall.ENOENT || errnoOf(err) == syscall.ENOTDIR}
	}
	ref.dirFD = dirFD

	dir, err := resolvedFDPath(dirFD)
	if err != nil {
		abs, absErr := filepath.Abs(dirArg)
		if absErr != nil {
			ref.close()
			return ref, &operandError{arg: arg, errno: errnoOf(err)}
		}
		dir = filepath.Clean(abs)
	}
	ref.dir = dir
	ref.name = name
	ref.path = joinOperandPath(dir, name)

	// An empty name is the operand "/" itself: there is no component left to look at,
	// so the opened directory *is* the object.
	var st syscall.Stat_t
	if name == "" {
		st, err = fstatFD(dirFD)
	} else {
		var fd int
		fd, err = openatPathNoFollow(dirFD, name)
		if err == nil {
			ref.objectFD = fd
			st, err = fstatFD(fd)
		}
	}
	if err != nil {
		errno := errnoOf(err)
		ref.close()
		return ref, &operandError{arg: arg, errno: errno,
			missing: errno == syscall.ENOENT || errno == syscall.ENOTDIR}
	}
	ref.st = st

	root, err := view.rootOf(ref.path)
	if err != nil {
		ref.close()
		return ref, &operandError{arg: arg, reason: err.Error()}
	}
	ref.root = root

	if err := checkNotPseudoFS(arg, &ref); err != nil {
		ref.close()
		return ref, err
	}
	if err := checkSlashFailsafe(arg, &ref, pol); err != nil {
		ref.close()
		return ref, err
	}
	if err := checkPreserveRootAll(arg, &ref, pol); err != nil {
		ref.close()
		return ref, err
	}
	if err := checkNotFileSystemRoot(arg, &ref); err != nil {
		ref.close()
		return ref, err
	}
	if err := checkNotInTrash(arg, &ref); err != nil {
		ref.close()
		return ref, err
	}

	inside, viewErr := view.travelsInside(ref.path)
	if viewErr == nil && len(inside) > 0 && !pol.allowMounted {
		// FR-29. The first mount point is enough to refuse, and it is the one the
		// user has to umount or move; the rest are reported by --fsck, not here.
		reason := fmt.Sprintf("contains mounted directory %s (use --allow-mounted-subtrees)",
			quoteName(inside[0].mountPoint))
		if pol.oneFileSystem {
			// FR-15: --one-file-system is the compatible alias of this policy, and
			// the user must be told which of the two they hit.
			reason += " (implied by --one-file-system)"
		}
		ref.close()
		return ref, &operandError{arg: arg, reason: reason}
	}
	ref.travels = inside

	if st.Dev != root.dev {
		ref.close()
		return ref, &operandError{arg: arg, reason: "cross-device trash destination"}
	}
	return ref, nil
}

// checkNotPseudoFS is FR-22. The filesystem name from the mount table is the primary
// evidence; statfs f_type is the fallback for the st_dev mode of FR-20, where the
// table gave nothing, and it is measured on the filesystem the *object* is on:
// for a symlink that is the containing directory, because the link itself is what
// moves (FR-33), not whatever it points at.
func checkNotPseudoFS(arg string, ref *operandRef) error {
	if name := pseudoFSName(ref.root.entry.fsType); name != "" {
		return &operandError{arg: arg,
			reason: fmt.Sprintf("pseudo filesystem '%s' is not supported", name)}
	}
	if ref.root.source != rootFromDevice {
		return nil
	}
	var (
		magic uint64
		err   error
	)
	if ref.st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		magic, err = fstatfsType(ref.dirFD)
	} else {
		magic, err = statfsType(ref.path)
	}
	if err != nil {
		return nil // no evidence, and FR-22 must not invent any
	}
	if name := pseudoFSByMagic(magic); name != "" {
		return &operandError{arg: arg,
			reason: fmt.Sprintf("pseudo filesystem '%s' is not supported", name)}
	}
	return nil
}

// checkNotFileSystemRoot is FR-23. The comparison is by st_dev and st_ino, not by path
// text: the same directory can be a filesystem root under one spelling and an ordinary
// directory under another (a bind mount does exactly that), and only the device/inode
// pair answers the question. On a machine without bind mounts the two comparisons give
// the same answer, so no ordinary test can tell them apart — closing that gap needs a
// bind mount, which needs root, and belongs with the root-only tests of stage 4.
func checkNotFileSystemRoot(arg string, ref *operandRef) error {
	if ref.st.Dev != ref.root.dev || (ref.st.Mode&syscall.S_IFMT) != syscall.S_IFDIR {
		return nil
	}
	rootSt, err := lstatPath(ref.root.root)
	if err != nil {
		// The root was just chosen from the table or by walking up, so failing to
		// stat it means it went away under us. Refuse: the alternative is moving a
		// directory that may be the root of the filesystem.
		return &operandError{arg: arg, errno: errnoOf(err), reason: "cannot read the filesystem root"}
	}
	if ref.st.Dev == rootSt.Dev && ref.st.Ino == rootSt.Ino {
		return &operandError{arg: arg, reason: "filesystem root"}
	}
	return nil
}

// checkNotInTrash is FR-24: a component of the operand's *resolved* path named like
// the trash directory. The resolution in ref.path is what makes this enough — a
// symlink that walks into a basket is resolved before the components are compared, so
// the component test already covers what a "is this under <root>/.trash" prefix test
// would catch, and covers the operand `.trash` itself as well. Checking both ways was
// the first version, and the mutation that deleted the prefix test proved it could
// never be the reason for a refusal: being inside <root>/<name>/ means one component
// is <name>.
func checkNotInTrash(arg string, ref *operandRef) error {
	name, err := trashDirNameFromEnv()
	if err != nil {
		return err
	}
	for _, component := range strings.Split(ref.path, "/") {
		if component == trashDirName || component == name {
			return &operandError{arg: arg, reason: "already in a trash directory"}
		}
	}
	return nil
}

// splitOperand turns an operand into the directory to open and the final component.
// The component is returned exactly as written (FR-41 records it that way) and trailing
// slashes are dropped, because "d/" names the directory d.
func splitOperand(arg string) (dir, name string) {
	body := strings.TrimRight(arg, "/")
	if body == "" {
		if arg == "" {
			return ".", "" // not a path at all; the kernel answers ENOENT
		}
		return "/", "" // the operand was some spelling of "/"
	}
	i := lastSlash(body)
	if i < 0 {
		return ".", body
	}
	if i == 0 {
		return "/", body[1:]
	}
	return body[:i], body[i+1:]
}

// joinOperandPath puts a resolved directory and a final component together without
// ever producing "//", which is what FR-20 would refuse as non-canonical.
func joinOperandPath(dir, name string) string {
	if name == "" {
		return dir
	}
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
}

// lastComponent is the final component of the operand as written, ignoring trailing
// slashes. It exists for the FR-5 refusal, where the point is what the user typed:
// `dir/.` is refused even though the kernel would resolve it to `dir`.
func lastComponent(arg string) string {
	body := strings.TrimRight(arg, "/")
	if body == "" {
		return ""
	}
	if i := lastSlash(body); i >= 0 {
		return body[i+1:]
	}
	return body
}

// resolvedFDPath asks the kernel where an open descriptor is. The answer is canonical:
// symbolic links and ".." are already resolved, which is what FR-20 requires before
// the mount table is consulted.
func resolvedFDPath(fd int) (string, error) {
	target, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return "", err
	}
	return cleanMountPath(target), nil
}

// errnoOf reduces an error to the errno a message should print. Everything here
// reaches the kernel through the wrappers in sys_linux.go, which return
// syscall.Errno, so anything else is a Go-level error whose text is the reason.
func errnoOf(err error) syscall.Errno {
	// errors.As rather than a type assertion: the wrapped forms are the ones that
	// appear as the code grows (a %w around an errno is how every message in this
	// program is built), and a rule that reads the errno of a wrapped error must keep
	// working when it is wrapped.
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}
	return 0
}
