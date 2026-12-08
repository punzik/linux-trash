package main

import (
	"fmt"
	"syscall"
)

// What a basket directory is allowed to be (FR-26) and what a user reads when one is
// refused (FR-26, FR-28). These are the checks `lookUpDir` and `ensureDir` are handed:
// the discovery in trashdir.go decides which names to look at, and every answer about
// ownership, mode and the sticky bit is stated here, in one place a reviewer can read
// at once. Nothing in this file opens, creates or renames anything.

// checkTrashRootStat is FR-26 for the shared directory: a real directory, not a
// symbolic link, owned by root or by us, and not world-writable unless the sticky
// bit stops other users from deleting each other's entries.
func checkTrashRootStat(path string, st syscall.Stat_t, owner int) error {
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
	case syscall.S_IFLNK:
		return unsafeTrashDirError(path, "it is a symbolic link")
	default:
		return unsafeTrashDirError(path, "it is not a directory")
	}
	if st.Uid != 0 && int(st.Uid) != owner {
		return unsafeTrashDirError(path, fmt.Sprintf("owner is uid %d", st.Uid))
	}
	if st.Mode&0o002 != 0 && st.Mode&syscall.S_ISVTX == 0 {
		return unsafeTrashDirError(path, "it is world-writable without the sticky bit")
	}
	return nil
}

// checkPerUserStat is FR-26 for <trash>/<uid>: ours alone, and 0700 alone.
func checkPerUserStat(path string, st syscall.Stat_t, owner int) error {
	if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return unsafeTrashDirError(path, "it is a symbolic link")
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return unsafeTrashDirError(path, "it is not a directory")
	}
	if int(st.Uid) != owner {
		return unsafeTrashDirError(path, fmt.Sprintf("owner is uid %d", st.Uid))
	}
	if st.Mode&0o777 != perUserMode {
		return unsafeTrashDirError(path, fmt.Sprintf("mode is %o, want %o", st.Mode&0o777, perUserMode))
	}
	return nil
}

// unsafeTrashDirError is the FR-26 message. The reason is appended after the
// fixed text: the message a user searches for stays exactly as specified, and the
// detail that tells them which check failed is still there.
func unsafeTrashDirError(path, reason string) error {
	return fmt.Errorf("unsafe trash directory %s: unexpected owner or mode (%s)", quoteName(path), reason)
}

// trashCreateError is FR-28: a basket that cannot be created in the root of a
// filesystem owned by root comes with the command that would fix it.
//
// The hint is printed only where `--init` would actually help — the permission
// family — because §8 ties the message to "permission denied", and telling a user
// to run something as root over ENOSPC or EDQUOT sends them to the wrong problem.
// The plain half of the message is unchanged for every cause (FR-6: the OS reason is
// always the last thing the user reads).
func trashCreateError(path string, cause error, owner int) error {
	if owner != 0 && (cause == syscall.EACCES || cause == syscall.EPERM || cause == syscall.EROFS) {
		// syscall.Errno formats as the lowercase kernel reason ("permission denied"),
		// which is what the FR-28 message asks for.
		// The root is printed raw, not through quoteName: §8 fixes this message with
		// an unquoted path ("trash --init /"), and the path here is a file system root,
		// which in practice is a mount point without spaces. A root that does need
		// quoting shows the raw bytes, so the user copies the path and quotes it
		// themselves; this is an accepted limitation, not a quoting bug.
		return fmt.Errorf("cannot create %s: %v (create it as root: trash --init %s)",
			quoteName(path), cause, dirForInitHint(path))
	}
	return fmt.Errorf("cannot create %s: %w", quoteName(path), cause)
}

// dirForInitHint drops the ".trash" component from the path in the hint, so the
// suggestion is "trash --init /" for "/.trash" and not "trash --init /.trash"
// (FR-28).
func dirForInitHint(path string) string {
	i := len(path)
	for i > 1 && path[i-1] == '/' {
		i--
	}
	if j := lastSlash(path[:i]); j >= 0 {
		if j == 0 {
			return "/"
		}
		return path[:j]
	}
	return "/"
}
