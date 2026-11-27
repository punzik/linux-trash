package main

import (
	"syscall"
	"unsafe"
)

// Low-level Linux primitives for the trash engine. Only what directory-relative,
// non-destructive operations need (FR-27, FR-30, NFR-4).
//
// Deliberately absent: any rename variant without RENAME_NOREPLACE, unlink,
// rmdir and truncate. A rename that replaces its destination destroys data just
// like unlink does, so it must not be reachable from the move path (AC-24).
// Name selection is protected against that by RENAME_NOREPLACE.

// Kernel constants that the syscall package does not export.
const (
	// atFDCWD is AT_FDCWD: "resolve relative names from the working directory".
	atFDCWD = -0x64
	// atEaccess is AT_EACCESS, required by the write-protected check of FR-13.
	atEaccess = 1 << 9
	// atSymlinkNofollow is AT_SYMLINK_NOFOLLOW, used by lstat-style checks.
	atSymlinkNofollow = 0x100
	// renameNoreplace is RENAME_NOREPLACE from linux/fs.h: the destination is never
	// replaced, which is the guarantee NFR-1 and FR-30 rest on.
	renameNoreplace = 1
)

// definedSyscallNumbers reports whether the port table provides both numbers. When
// it does not, every primitive fails with ENOSYS instead of issuing syscall 0, which
// is a real call on every architecture (read on x86-64, io_setup on the asm-generic
// table). It is a function of its arguments so that the refusal can be tested on any
// architecture: the branch that keeps an undefined port from calling something
// unrelated is otherwise only reachable on hardware the gate never runs on (R4-7).
func definedSyscallNumbers(renameat2, fstatAt uintptr) bool {
	return renameat2 != 0 && fstatAt != 0
}

// archSupportsSyscalls is the same question asked of this build's table. It is a
// constant, not a variable: the two inputs are constants, NFR-9 allows package-level
// state only in main.go, and a value that cannot change at run time cannot be
// tampered with by an init function (R6-6).
const archSupportsSyscalls = sysRenameat2 != 0 && sysFstatAt != 0

// openatDir opens a directory relative to dirFD. With noFollow the call refuses
// a symbolic link (ELOOP), which is what keeps a hostile trash directory from
// redirecting the engine elsewhere (FR-26, FR-27, NFR-3).
func openatDir(dirFD int, name string, noFollow bool) (int, error) {
	// The access mode is written out at each call rather than accumulated in a
	// variable: the AC-24 rule can only clear a raw open when it can read the flags
	// as a compile-time constant, and a mode the reviewer cannot see in the source is
	// a mode no rule can vouch for (AC-24, R5-1).
	const readOnly = syscall.O_RDONLY | syscall.O_DIRECTORY
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return -1, err
	}
	var fd uintptr
	var errno syscall.Errno
	if noFollow {
		fd, _, errno = syscall.Syscall6(syscall.SYS_OPENAT, uintptr(dirFD),
			uintptr(unsafe.Pointer(p)), uintptr(readOnly|syscall.O_NOFOLLOW), 0, 0, 0)
	} else {
		fd, _, errno = syscall.Syscall6(syscall.SYS_OPENAT, uintptr(dirFD),
			uintptr(unsafe.Pointer(p)), uintptr(readOnly), 0, 0, 0)
	}
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

// mkdiratMode creates a directory relative to dirFD. The mode is passed
// explicitly, but the kernel applies the process umask to it, so callers that
// need an exact mode follow up with fchmod (FR-25).
func mkdiratMode(dirFD int, name string, mode uint32) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(syscall.SYS_MKDIRAT, uintptr(dirFD),
		uintptr(unsafe.Pointer(p)), uintptr(mode))
	if errno != 0 {
		return errno
	}
	return nil
}

// renameNoReplace moves oldName (under oldDirFD) to newName (under newDirFD)
// and fails with EEXIST if the destination already exists. This is the only
// rename in the program (FR-30): a name collision must never overwrite an
// existing entry.
func renameNoReplace(oldDirFD int, oldName string, newDirFD int, newName string) error {
	if !archSupportsSyscalls {
		return syscall.ENOSYS
	}
	op, err := syscall.BytePtrFromString(oldName)
	if err != nil {
		return err
	}
	np, err := syscall.BytePtrFromString(newName)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(sysRenameat2, uintptr(oldDirFD),
		uintptr(unsafe.Pointer(op)), uintptr(newDirFD), uintptr(unsafe.Pointer(np)),
		renameNoreplace, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// fstatAt is lstat(2) relative to a directory file descriptor. The last
// component is resolved without following a final symbolic link (FR-33).
func fstatAt(dirFD int, name string) (syscall.Stat_t, error) {
	var st syscall.Stat_t
	if !archSupportsSyscalls {
		return st, syscall.ENOSYS
	}
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return st, err
	}
	_, _, errno := syscall.Syscall6(sysFstatAt, uintptr(dirFD),
		uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&st)),
		uintptr(atSymlinkNofollow), 0, 0)
	if errno != 0 {
		return st, errno
	}
	return st, nil
}

// lstatPath is lstat(2) on a path.
func lstatPath(path string) (syscall.Stat_t, error) {
	return fstatAt(atFDCWD, path)
}

// fstatFD describes an open descriptor; used to confirm that a directory is
// still what the engine thinks it is after opening it (FR-26).
func fstatFD(fd int) (syscall.Stat_t, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return st, err
	}
	return st, nil
}

// statfsType returns f_type of the filesystem holding path (FR-22).
func statfsType(path string) (uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, err
	}
	return uint64(s.Type), nil
}

// fstatfsType returns f_type of the filesystem an open fd lives on.
func fstatfsType(fd int) (uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &s); err != nil {
		return 0, err
	}
	return uint64(s.Type), nil
}

// statfsNameLen returns f_namelen: the longest file name the filesystem
// accepts, which is what the name truncation of FR-31 is measured against.
func statfsNameLen(path string) (uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, err
	}
	return uint64(s.Namelen), nil
}

// writableEaccess reports whether the effective user may write the path, with
// the faccessat(AT_EACCESS) semantics rm uses to decide whether to ask about a
// write-protected object (FR-12, FR-13).
func writableEaccess(path string) error {
	return syscall.Faccessat(atFDCWD, path, wOk, atEaccess)
}

// wOk is W_OK; the syscall package does not export the access mode constants.
const wOk = 2

// closeFD closes a raw descriptor, ignoring the error: nothing is left to do
// with the descriptors here, and they are all read-only.
func closeFD(fd int) {
	if fd >= 0 {
		_ = syscall.Close(fd)
	}
}
