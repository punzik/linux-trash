package main

import (
	"encoding/binary"
	"syscall"
)

// The walk half of the move engine: what an operand is allowed to be under the flags
// the user gave (FR-9), and the directory scan that decides whether a directory is empty
// enough to move with -d. Both are reads: nothing here creates, moves or deletes, so the
// whole file sits before the first write in the order of steps documented in move.go.
// objectTypeName belongs here too rather than next to the journal it feeds: it names the
// mode of an object the walk has already looked at, and it decides nothing.
// objectTypeName is the type field of the journal (FR-41). The set is closed: a mode
// that maps to none of these must not be described as something it is not.
func objectTypeName(mode uint32) string {
	switch mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		return "dir"
	case syscall.S_IFREG:
		return "file"
	case syscall.S_IFLNK:
		return "symlink"
	case syscall.S_IFIFO:
		return "fifo"
	case syscall.S_IFSOCK:
		return "socket"
	case syscall.S_IFCHR:
		return "chardev"
	case syscall.S_IFBLK:
		return "blockdev"
	}
	return "unknown"
}

// classifyOperand is FR-9: which objects move without further ado, and which are
// refused because of the flags the user gave.
//
// Only a directory needs a decision. A symbolic link, a fifo, a socket or a device
// node moves as itself (FR-33) and needs no flag, exactly as rm needs none to remove
// one. The emptiness probe below is the only directory read the engine does, and -r
// never reaches it: the whole subtree moves with one rename (FR-35), which is also
// what AC-15 measures with strace -c.
func classifyOperand(ref *operandRef, recursive, dir bool) error {
	if ref.st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return nil
	}
	if recursive {
		return nil
	}
	if !dir {
		return &operandError{arg: ref.arg, errno: syscall.EISDIR}
	}
	empty, err := dirIsEmpty(ref.dirFD, ref.name)
	if err != nil {
		return &operandError{arg: ref.arg, errno: errnoOf(err)}
	}
	if !empty {
		// ENOTEMPTY's strerror is "Directory not empty", which is the text FR-9 asks
		// for: the kernel wording is reused instead of typed here, for the same reason
		// the messages of FR-6 print errno.Error().
		return &operandError{arg: ref.arg, errno: syscall.ENOTEMPTY}
	}
	return nil
}

// dirIsEmpty reports whether the directory has no entries other than "." and "..".
//
// rm -d gets this answer from rmdir's ENOTEMPTY; this program never removes a
// directory, so it has to look. The read is directory-relative and refuses a symbolic
// link (FR-27), and it uses the descriptor the checks already hold.
//
// A directory whose contents cannot be read is refused, with the errno of the read
// (EACCES for a mode 000 directory). That is a difference from `rm -d`, which moves the
// directory without ever asking whether it is empty, and it is recorded as X-12: the
// promise of `-d` is "empty", the kernel does not check emptiness on a rename, so
// answering "empty" without reading would move a full directory under the name of an
// empty one.
func dirIsEmpty(dirFD int, name string) (bool, error) {
	fd, err := openatDir(dirFD, name, true)
	if err != nil {
		return false, err
	}
	defer closeFD(fd)

	buf := make([]byte, 4096)
	for {
		n, err := syscall.Getdents(fd, buf)
		if err != nil {
			return false, err
		}
		if n == 0 {
			return true, nil
		}
		if _, entries := scanDirents(buf[:n]); entries > 0 {
			return false, nil
		}
	}
}

// linux_dirent64 field offsets (include/uapi/linux/types.h), pinned against the
// standard library's mirror of the same struct by
// TestDirentLayoutMatchesTheKernelMirror. The name starts right after the type byte.
//
// The layout is the one the kernel fills for getdents64, and syscall.Getdents issues
// SYS_GETDENTS64 on every port this project builds for (amd64, arm64, riscv64 — each
// has its own zsyscall file, and all three call SYS_GETDENTS64), so the offsets below
// describe what the buffer actually holds on all of them. The old getdents, which
// would need a different layout, is not reachable through this wrapper.
const (
	dirent64Reclen = 16
	dirent64Type   = 18
	dirent64Name   = 19
)

// scanDirents walks one getdents buffer and counts the entries that mean "this
// directory has something in it": every entry except "." and "..".
//
// The "." decision is made on the name, not on the inode or on d_type: DT_DIR is what
// "." and ".." report, but a filesystem that does not know a type reports DT_UNKNOWN,
// and a name-based rule is the only one that does not depend on what the filesystem
// chose to fill in. A directory holding only "." and ".." is empty, which is the same
// thing the kernel means by "directory not empty".
func scanDirents(buf []byte) (rest []byte, entries int) {
	rest = buf
	for len(rest) > 0 {
		if len(rest) < dirent64Name {
			// A record shorter than its fixed part cannot be interpreted. Counting it
			// is the only answer that cannot call a non-empty directory empty.
			return nil, entries + 1
		}
		reclen := int(binary.LittleEndian.Uint16(rest[dirent64Reclen:]))
		if reclen <= dirent64Name {
			// Not a dirent stream this code understands: stop and report what was
			// counted, counting the unreadable record as an entry. The kernel pads
			// records to 8 bytes, so reaching this needs a broken or hostile
			// filesystem, and "not empty" is the safe answer.
			return nil, entries + 1
		}
		if reclen > len(rest) {
			reclen = len(rest)
		}
		if !isDotEntry(rest[dirent64Name:reclen]) {
			entries++
		}
		rest = rest[reclen:]
	}
	return rest, entries
}

// isDotEntry reports whether a dirent name is "." or ".." (a dirent name is NUL
// padded, so the padding is dropped first).
func isDotEntry(name []byte) bool {
	n := len(name)
	for n > 0 && name[n-1] == 0 {
		n--
	}
	if n == 1 {
		return name[0] == '.'
	}
	return n == 2 && name[0] == '.' && name[1] == '.'
}
