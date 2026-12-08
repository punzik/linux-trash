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
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
// The directory part of the operand is resolved to its real path first, because the basket
// a later move will use is the basket of the filesystem the object is on, and checkOperand
// reaches that place through the descriptor it opens and asks the kernel. Cleaning the text
// instead prepared the basket of the filesystem a symbolic link *sits* on, for a move that
// then went elsewhere (review finding of v0.1.0, "CLI и планирование"). The last component
// stays as typed, as it does in `src` (FR-41): a symbolic link is moved as a link (FR-33),
// so its filesystem is its parent's.
//
// The operand does not have to exist: the mount table answers for a path that is not there
// yet ("--init /srv/new" prepares the filesystem where /srv/new will be), and only the
// st_dev fallback of FR-20 needs the path to exist, in which case its failure is this
// operand's error and no other's.
func initOperandRoot(op string, stderr ...io.Writer) (string, error) {
	// An empty operand names nothing, and the move path answers it the same way
	// (checks.go: ENOENT before a single open): resolving "" to the working directory
	// would silently prepare the filesystem of the cwd, which is not what an empty
	// argument asks for (review finding N-2 of 3e).
	if op == "" {
		return "", fmt.Errorf("cannot init %s: %s", quoteName(op), errnoReason(syscall.ENOENT))
	}
	resolved, err := initResolvePath(op)
	if err != nil {
		return "", err
	}
	sel, err := fsRootOf(resolved, stderr...)
	if err != nil {
		return "", err
	}
	return sel.root, nil
}

// initResolvePath makes an operand absolute and resolves the directory part of it to its
// real path (FR-20, FR-57). The last component stays as typed, because that is the rule the
// move path applies to `src` (FR-41: "the directory is resolved to its real path, the last
// component as given"): an operand that is a symbolic link is moved as a link (FR-33), so
// the filesystem it belongs to is its parent's, and `--init link` has to prepare the basket
// of the filesystem a later move of that same operand will use.
//
// The directory does not have to exist: "--init /srv/new" prepares the filesystem where
// /srv/new will be, so the path is resolved as far as it exists and the rest is appended as
// typed. EvalSymlinks is asked about the whole directory first, which resolves "." and
// ".." by the kernel's rules - component by component, over the links as they are - and not
// by filepath.Clean. Only when a component is missing does the walk start, and then a "."
// or ".." is refused: what follows a missing component is text, and text over a name that
// could be a link is a guess about a place (the rule restore.go applies to a relative
// operand whose parent is gone).
func initResolvePath(op string) (string, error) {
	abs := op
	if !filepath.IsAbs(abs) {
		wd, err := workingDirectory()
		if err != nil {
			return "", fmt.Errorf("cannot init %s: %w", quoteName(op), err)
		}
		abs = joinOperandPath(wd, abs)
	}
	dir, name := splitOperand(abs)
	// A last component that is a dot names a directory rather than an object, so it is
	// resolved with the rest of the path: `--init .` prepares the filesystem of the working
	// directory, which is the only thing it can mean.
	if name == "." || name == ".." {
		dir, name = joinOperandPath(dir, name), ""
	}
	resolved, err := resolveInitDir(dir)
	if err != nil {
		return "", fmt.Errorf("cannot init %s: %s", quoteName(op), err)
	}
	return joinOperandPath(resolved, name), nil
}

// resolveInitDir resolves an absolute directory path as far as it exists. The components
// are taken from the typed text - not from filepath.Dir, which cleans its result and would
// make "/data" come back as "//data" once the root was resolved - and put back together
// with joinOperandPath, which never produces "//" (FR-20 refuses that as non-canonical).
func resolveInitDir(dir string) (string, error) {
	tail := ""
	for prefix := dir; ; {
		resolved, err := filepath.EvalSymlinks(prefix)
		if err == nil {
			return joinOperandPath(resolved, tail), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			// EACCES, ELOOP, ENOTDIR: the kernel answered about the path as it is, and a
			// textual answer would name a place this path does not reach.
			return "", initPathError(err)
		}
		if prefix == "/" {
			return "", initPathError(err)
		}
		i := strings.LastIndexByte(prefix, '/')
		comp := prefix[i+1:]
		if comp == "" {
			// A spelling like "/a//b" has an empty component, which the kernel reads as the
			// same directory. Stripping it here keeps it out of the tail: put back, it would
			// make a "//" that FR-20 refuses as non-canonical.
			prefix = prefix[:i]
			if prefix == "" {
				prefix = "/"
			}
			continue
		}
		if comp == "." || comp == ".." {
			return "", fmt.Errorf("%s cannot be resolved past a component that does not exist",
				quoteName(comp))
		}
		prefix = prefix[:i]
		if prefix == "" {
			prefix = "/"
		}
		if tail == "" {
			tail = comp
		} else {
			tail = comp + "/" + tail
		}
	}
}

// initPathError renders a resolution failure the way the rest of the program prints errnos
// ("Permission denied", not the Go path error naming the syscall that noticed). A failure
// that is not an errno keeps its own sentence, without the name of the function that raised
// it: "too many links" is worth reading, "EvalSymlinks: too many links" is not.
func initPathError(err error) error {
	if errno := errnoOf(err); errno != 0 {
		return errors.New(errnoReason(errno))
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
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
