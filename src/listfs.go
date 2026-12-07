package main

// Which filesystem a `--list` reads (FR-50). This is the part of the listing that answers
// with a path, so it is kept where the path rules can be read in one place: the scope of
// the listing and the `src` values in the journal are written by the move, which resolves
// the directory of an operand through an open descriptor, and a selector that spelled its
// path differently would report on another basket with exit 0. The tests for this file are
// in listfs_test.go, for the same reason the working-directory tests are there.

import (
	"fmt"
	"syscall"
)

// listTargetPath is the path whose filesystem decides which basket is listed.
//
// The answer has to live in the same space as the `src` values it is compared with, and
// those are written by the move: its directory part is the *opened* directory read back
// through /proc/self/fd (checks.go), so symbolic links are resolved by the kernel and the
// name is appended as written. Taking `--fs` as text would put it in a different space —
// with `--fs=/home/user/backup` and `backup` a symlink onto another filesystem, the mount
// table would be matched against the path the *symlink* lives on, and the listing would
// answer about a different basket with exit 0 while the records under that path name the
// filesystem they were moved from. So this resolves the path the way the move resolves it:
// open it, ask the kernel where the descriptor is.
//
// Three things come out of that. The path has to exist, which closes the typo case: rootOf
// matches mount points by prefix, so `--fs=/nope` on a machine without that directory
// would otherwise report the basket of `/` as if it were the one asked for. `.` and `..`
// need no rule of their own — the kernel resolves them, so `--fs=..` honestly means "the
// filesystem of the parent directory", and nothing here is resolved textually (which is
// what the canonical-path rule of the operands exists to prevent). And a path whose last
// component is a symlink onto another filesystem selects the filesystem reached through
// it, which is what a user standing in that directory means and what a move of a file
// inside it would have used.
func listTargetPath(o *options) (string, error) {
	if !o.value("--fs") {
		// The working directory: getwd answers with the path the kernel resolved, so it
		// is already in the space the journal writes — see workingDirectory.
		cwd, err := workingDirectory()
		if err != nil {
			return "", fmt.Errorf("cannot read the working directory: %w", err)
		}
		return cwd, nil
	}
	if o.fsPath == "" {
		// `--fs=` is an option the user gave with an empty value, and the empty path is
		// not a path: falling back to the working directory here would answer about a
		// filesystem the command line did not name.
		return "", newUsageError("option '--fs' requires an argument")
	}
	path := cleanMountPath(o.fsPath)
	fsRootError := func(err error) error {
		return fmt.Errorf("cannot read the filesystem root of %s: %w", quoteName(path), err)
	}

	fd, err := openatDir(atFDCWD, path, false)
	if err == nil {
		defer closeFD(fd)
		resolved, err := resolvedFDPath(fd)
		if err != nil {
			return "", fsRootError(err)
		}
		return resolved, nil
	}
	if errnoOf(err) != syscall.ENOTDIR {
		// Anything but "this is not a directory" is the answer about this path: it does
		// not exist, it is not reachable, it is not ours to search. Trying the parent for
		// those would report something other than what the user named.
		return "", fsRootError(err)
	}

	// Not a directory, so the path names a file (`--fs=/etc/hosts` means the filesystem
	// hosts sits on). The parent is resolved and the name is appended as written — the
	// same pair the move writes into `src` — and the name has to be there: the parent
	// existing says nothing about it. A path that does not exist at all never reaches
	// this branch; the open above answered ENOENT about the name the user wrote.
	dirArg, name := splitOperand(path)
	dirFD, err := openatDir(atFDCWD, dirArg, false)
	if err != nil {
		return "", fsRootError(err)
	}
	defer closeFD(dirFD)
	if _, err := fstatAt(dirFD, name); err != nil {
		return "", fsRootError(err)
	}
	dir, err := resolvedFDPath(dirFD)
	if err != nil {
		return "", fsRootError(err)
	}
	return joinOperandPath(dir, name), nil
}
