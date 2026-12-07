package main

// --init (FR-57): the mode that prepares a filesystem for the basket instead of
// using it. Root runs it, and it creates the two components FR-25 names — `.trash`
// at 1777 root:root and the caller's `<uid>` directory at 0700 — at the root of
// each operand's filesystem, idempotently, and says with -v what it created.
//
// The mode is deliberately thin. Everything that makes a basket — the order of
// stat, create and re-check, the FR-26 checks on both components, the explicit
// modes applied with mkdirat+fchmod — already lives in openTrashDirs, where the
// move path has exercised it since stage 1, and duplicating it here would be a
// second implementation of the same safety story (NFR-3, NFR-4). What is new is
// only the discipline around it: the root requirement (D3-41), the per-operand
// root resolution and de-duplication (D3-40), and the -v report of what was
// created, whose fact comes from the creating branch itself (D3-43).
//
// No new syscall and no new destructive primitive: openTrashDirs reaches mkdirat
// and fchmod, both of which the product has used since stage 1, so the AC-24
// guards and the allow-lists are untouched by this mode (D3-42).

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// initMode is the entry point registered for --init.
func initMode(o *options, _ io.Reader, stdout, stderr io.Writer) int {
	// FR-57 names its operands: a --init with no path has nothing to prepare, and
	// the refusal is the FR-2c shape the combination rules already use
	// ("option --json requires --list"), so the line reads as what it is.
	if len(o.operands) == 0 {
		return reportError(newUsageError("option --init requires a path"), stderr)
	}
	// D3-41: the refusal comes before the first syscall, not from the kernel's EACCES.
	// On a directory the caller owns, mkdirat would succeed and leave a basket that
	// FR-57 did not promise — not root:root — and a basket of the wrong owner is worse
	// than a refusal, because the next run would trust it.
	if os.Getuid() != 0 {
		return reportError(newBareError("refusing to init: --init requires root (uid 0)"), stderr)
	}

	code := exitOK
	// The same filesystem may be named by more than one operand ("/", "/usr"): the
	// basket is one, and -v would report it as created twice if every operand ran.
	seen := map[string]bool{}
	for _, op := range o.operands {
		root, err := initOperandRoot(op, stderr)
		if err != nil {
			reportError(err, stderr)
			code = exitFailure
			continue
		}
		if seen[root] {
			continue
		}
		seen[root] = true
		if initOneRoot(o, root, stdout, stderr) != exitOK {
			code = exitFailure
		}
	}
	return code
}

// initOperandRoot resolves one operand to the root of its filesystem (FR-20).
//
// The operand is made absolute and cleaned textually: --init creates a basket at a
// filesystem root, so what matters is which mount table entry covers the path, and
// that is the same textual choice the table itself makes. Symbolic links are not
// resolved — a path through a symlink names the filesystem the link sits on, which
// is the filesystem the operand, as written, belongs to.
//
// The operand does not have to exist: the mount table answers for a path that is
// not there yet ("--init /srv/new" prepares the filesystem where /srv/new will be),
// and only the st_dev fallback of FR-20 needs the path to exist, in which case its
// failure is this operand's error and no other's.
func initOperandRoot(op string, stderr ...io.Writer) (string, error) {
	// An empty operand names nothing, and the move path answers it the same way
	// (checks.go: ENOENT before a single open): resolving "" to the working directory
	// would silently prepare the filesystem of the cwd, which is not what an empty
	// argument asks for (review finding N-2 of 3e).
	if op == "" {
		return "", fmt.Errorf("cannot init %s: %s", quoteName(op), errnoReason(syscall.ENOENT))
	}
	abs, err := filepath.Abs(op)
	if err != nil {
		return "", fmt.Errorf("cannot resolve %s: %w", quoteName(op), err)
	}
	sel, err := fsRootOf(filepath.Clean(abs), stderr...)
	if err != nil {
		return "", err
	}
	return sel.root, nil
}

// initOneRoot prepares the basket of one filesystem root and prints, under -v,
// the components that were created (D3-43). An existing basket that passes the
// FR-26 checks is left as it is and nothing is printed: FR-57 calls that exit 0
// without changes, and the success of a mode that changed nothing has nothing to
// report (D3-18).
func initOneRoot(o *options, root string, stdout, stderr io.Writer) int {
	dirs, err := openTrashDirs(root)
	if err != nil {
		// FR-26 (unsafe basket), FR-28 (cannot create) and the read failures all
		// arrive here with their own messages; --init adds none of its own.
		return reportError(err, stderr)
	}
	defer dirs.close()

	// The vfat/exfat caveat of trashdir.go: the mode bits come from the mount
	// options, the sticky bit cannot be stored, and --init is exactly the mode whose
	// promise is the mode bits. Silently not managing the promise is what §8 says to
	// warn about, so the warning is the move engine's own, word for word (D3-44).
	if dirs.stickyUnsupported != "" {
		diagf(stderr, "warning: %s: filesystem %s does not support the sticky bit",
			quoteName(dirs.trashPath), dirs.stickyUnsupported)
	}

	if o.verbose {
		if dirs.createdTrash {
			fmt.Fprintf(stdout, "created %s\n", quoteName(dirs.trashPath))
		}
		if dirs.createdUserDir {
			fmt.Fprintf(stdout, "created %s\n", quoteName(dirs.uidPath))
		}
	}
	return exitOK
}
