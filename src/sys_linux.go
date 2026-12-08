package main

import (
	"syscall"
	"unsafe"
)

// Low-level Linux primitives for the trash engine. Only what directory-relative,
// non-destructive operations need (FR-27, FR-30, NFR-4).
//
// Deliberately absent: any rename variant without RENAME_NOREPLACE, rmdir and
// truncate. A rename that replaces its destination destroys data just
// like unlink does, so it must not be reachable from the move path (AC-24).
// Name selection is protected against that by RENAME_NOREPLACE.
//
// Since 3c this file also holds the two destructive primitives of --purge
// (unlinkNameFD and removeEmptyDirFD). They live here rather than next to their caller
// for the same reason renameNoReplace does: the guard reads the flag word of a raw call
// at the call site, and a flag that reaches the kernel through a parameter is a flag no
// rule can vouch for. purgeops.go is what decides *which* of the two an object gets, and
// that decision is one screen a reviewer can read (NFR-4, D3-5).

// Kernel constants that the syscall package does not export.
const (
	// oPath opens a reference to the name without opening its data or device.
	oPath = 0x200000
	// atFDCWD is AT_FDCWD: "resolve relative names from the working directory".
	atFDCWD = -0x64
	// atEaccess is AT_EACCESS, required by the write-protected check of FR-13.
	atEaccess = 1 << 9
	// atSymlinkNofollow is AT_SYMLINK_NOFOLLOW, used by lstat-style checks.
	atSymlinkNofollow = 0x100
	// renameNoreplace is RENAME_NOREPLACE from linux/fs.h: the destination is never
	// replaced, which is the guarantee NFR-1 and FR-30 rest on.
	renameNoreplace = 1
	// atRemoveDir is AT_REMOVEDIR from linux/fs.h: unlinkat(2) removes a directory
	// instead of a name, and only an empty one (the kernel answers ENOTEMPTY otherwise).
	// It is a package-level constant for the same reason renameNoreplace is: the rule that
	// reads the flag word of a raw call resolves an identifier, and a bare 0x200 at the
	// call site is a number nobody reviewed (AC-24, R8-2).
	atRemoveDir = 0x200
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

// openatDirSearch opens a directory to be used as the dirfd of a move, without the read
// permission that listing it would need (O_PATH|O_DIRECTORY). Renaming a known name out
// of a directory asks the kernel for search and write on it, not read: `rm d/f` succeeds
// where d is mode 300, and an engine that opened the parent O_RDONLY refused there with
// "Permission denied" for a reason the user could not act on (FR-1: no undocumented
// deviation from rm). Everything the
// move asks of the descriptor works on an O_PATH one - readlink of /proc/self/fd, fstatat,
// faccessat, fstatfs, a further openat and renameat2 - and the object itself is still
// opened on its own, so no check learns less than before. The restore side keeps a readable
// parent on purpose: it flushes that directory with fsync before the journal may say the
// object moved (D3-4), and fsync on an O_PATH descriptor is EBADF.
func openatDirSearch(dirFD int, name string) (int, error) {
	return syscall.Openat(dirFD, name, oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
}

// openatPathNoFollow pins one name, including a symlink itself, without
// following it or touching the object: a FIFO or device node can be inspected
// without activating it. Used by the purge mount check and by checkOperand,
// which holds the descriptor so the checked inode cannot be freed and its
// number reused while the move is still deciding.
func openatPathNoFollow(dirFD int, name string) (int, error) {
	return syscall.Openat(dirFD, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
}

// mkdiratModeExact creates a directory with exactly mode, whatever the process umask
// is. mkdirat applies the umask, and FR-25's modes are promises: under a strict mask
// the basket would be created 0000 — not merely wrong but unopenable, so the run could
// not even check it, and the directory it left behind would be refused by every later
// run.
//
// The umask is cleared for the one call rather than chmod-ing the name afterwards: a
// name resolved twice is what FR-27 and NFR-3 forbid, and the parent of ".trash" is the
// filesystem root, which carries no invariant that would keep another user from
// replacing the name between the mkdir and a chmod. The window this opens is the
// process umask for the length of one syscall, and no other goroutine of this program
// creates files: the signal watcher and the question reader only wait on channels and
// stdin.
func mkdiratModeExact(dirFD int, name string, mode uint32) error {
	old := syscall.Umask(0)
	err := mkdiratMode(dirFD, name, mode)
	syscall.Umask(old)
	return err
}

// mkdiratMode creates a directory relative to dirFD and lets the kernel apply the
// process umask to the mode. It is the primitive mkdiratModeExact is built on and what
// the tests use to show the mask really does weaken a bare mkdir; the product creates
// baskets through mkdiratModeExact.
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

// unlinkNameFD removes one name relative to dirFD. This is the destructive half of the
// engine and the only way --purge reaches it (FR-30, NFR-4). The flag word is the literal
// 0, which unlinkat(2) documents as "remove a name": the call cannot remove a directory,
// cannot follow a symbolic link (the name itself is removed, never its target) and cannot
// reach anything the descriptor does not name.
func unlinkNameFD(dirFD int, name string) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(syscall.SYS_UNLINKAT, uintptr(dirFD),
		uintptr(unsafe.Pointer(p)), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// removeEmptyDirFD removes one directory relative to dirFD, and the kernel refuses unless
// it is empty (ENOTEMPTY otherwise). It exists because D3-27 lets --purge take away a tree
// that `-r` moved in with one rename: the files inside go through unlinkNameFD, the
// directories bottom-up through this one, and a directory that is not empty is left where
// it is rather than walked into.
//
// AT_REMOVEDIR is written as a package-level constant rather than as 0x200 at the call
// site for the reason renameNoreplace is: the rule that reads the flag word of a raw call
// resolves an identifier, and a number nobody named is a number no rule can vouch for
// (AC-24, R8-2).
func removeEmptyDirFD(dirFD int, name string) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(syscall.SYS_UNLINKAT, uintptr(dirFD),
		uintptr(unsafe.Pointer(p)), atRemoveDir)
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

// fstatfsFreeBytes returns the space a filesystem has for an unprivileged writer on the
// filesystem of an open descriptor: Bavail blocks of Bsize bytes. It lives here rather
// than at the call site because this file is where the raw syscalls are kept, and the
// syscall-discipline rules of AC-24 read it as the list of them.
func fstatfsFreeBytes(fd int) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}

// workingDirectory answers with the directory the kernel says the process is in, which
// is the only form that can be compared with what the journal wrote.
//
// os.Getwd cannot be used for that. It takes $PWD literally whenever $PWD names an object
// that stat() calls the same as `.` — its own source calls the rule a kludge — and a shell
// that got here through a symlink is exactly that case: $PWD is `/srv/link`, the journal
// says the object came from `/srv/real`, and the two are the same directory. Compared as
// text they are different directories, so `--list` reports an empty basket with exit 0
// about a basket that holds the object, and `--fs` picks the filesystem the symlink is on
// rather than the one it points to. Both are the failure L-10 was written to prevent; the
// move path never had it because it resolves the operand through an open descriptor
// instead of trusting a path string.
//
// The other half of the reason is the failure mode: getcwd(2) answers ENOENT once the
// directory has been unlinked. A read of /proc/self/fd would not fail there — it hands
// back the stale path with " (deleted)" on the end, which is a scope that matches nothing,
// and an empty scope is the one value that silently widens a listing to every orphan.
func workingDirectory() (string, error) {
	return syscall.Getwd()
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

// faccessWritable is faccessat(2) with W_OK and AT_EACCESS, asked of a directory
// descriptor and a name. This is the check that decides whether an object is
// write-protected (FR-13), and it is asked of the same descriptor the checks used: the
// object that was checked is the object whose permissions are judged (NFR-3).
//
// A symbolic link is passed through: rm's write-protected question is never asked for
// a link (FR-13), and the caller decides that from the lstat it already has, so this
// function does not set AT_SYMLINK_NOFOLLOW and matches what rm asks of the name.
func faccessWritable(dirFD int, name string) error {
	return syscall.Faccessat(dirFD, name, wOk, atEaccess)
}

// wOk is W_OK; the syscall package does not export the access mode constants.
const wOk = 2

// tcgetsRequest is TCGETS, the ioctl that reads a terminal's attributes. It is the
// number isatty(3) asks for: glibc's isatty issues TCGETS and calls a descriptor a
// terminal when that succeeds and nothing else. The value is the same on every
// architecture this project builds for, so it is not split across sysnum_*.go the way
// the architecture-dependent syscall numbers are.
const tcgetsRequest = 0x5401

// isTerminal reports whether fd is a terminal, which is the half of FR-13 that decides
// whether a write-protected object is asked about at all: without `-i` the question is
// asked only when somebody is standing at the keyboard to answer it.
//
// TCGETS copies the terminal's own settings out. It cannot change a byte of anything and
// it carries no flag word, which is why it joins the syscall allow-list (AC-24) with
// flagsArg -1 rather than under a vocabulary some rule has to read.
func isTerminal(fd int) bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd),
		uintptr(tcgetsRequest), uintptr(unsafe.Pointer(&t)))
	return errno == 0
}

// closeFD closes a raw descriptor, ignoring the error: nothing is left to do
// with the descriptors here, and they are all read-only.
func closeFD(fd int) {
	if fd >= 0 {
		_ = syscall.Close(fd)
	}
}

// fchmodFD sets the mode of an open descriptor. It exists because mkdirat applies
// the process umask, while FR-25 promises exact modes for the trash directory:
// the mode has to be stated once, after creation, on the object that was created.
func fchmodFD(fd int, mode uint32) error {
	return syscall.Fchmod(fd, mode)
}

// openatJournal opens (or creates) the metadata journal inside the per-user trash
// directory (FR-40).
//
// The flags are written out here instead of arriving as a parameter: the AC-24 rule
// can only clear a destructive open when it can evaluate the flag word at the raw
// call site, and a wrapper that took the mode as an argument would make every
// caller invisible to it (AC-24, R5-1, R11-1). O_RDWR allows checking the tail on
// the same locked descriptor (FR-42a); O_APPEND keeps writes append-only.
// O_NOFOLLOW refuses links and O_CREAT creates the journal on the first run.
// This is entry `sys_linux.go:O_APPEND|O_CREAT|O_RDWR#1` in dev/allowlist.md.
func openatJournal(dirFD int, name string) (int, error) {
	const journalFlags = syscall.O_RDWR | syscall.O_APPEND | syscall.O_CREAT | syscall.O_NOFOLLOW
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return -1, err
	}
	fd, _, errno := syscall.Syscall6(syscall.SYS_OPENAT, uintptr(dirFD),
		uintptr(unsafe.Pointer(p)), uintptr(journalFlags), uintptr(indexFileMode), 0, 0)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

// openatTemp creates the compaction temporary file of FR-45 inside the per-user trash
// directory and refuses anything that is already there.
//
// The flags are the same rule as openatJournal's: written out at the call site, because
// the AC-24 rule can only clear a destructive open when it can evaluate the flag word
// there. O_EXCL is the point of this one and the difference from the journal open: the
// temporary file is created new and never replaces anything, so a leftover of an
// interrupted compaction is an error (EEXIST) rather than something to overwrite
// silently. The caller removes a leftover deliberately (unlinkNameFD, D3-5) before
// calling here. The key this site adds to the allow-list is
// `sys_linux.go:O_CREAT|O_EXCL|O_WRONLY#2` (dev/allowlist.md, D3-36).
func openatTemp(dirFD int, name string) (int, error) {
	const tempFlags = syscall.O_WRONLY | syscall.O_CREAT | syscall.O_EXCL | syscall.O_NOFOLLOW
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return -1, err
	}
	fd, _, errno := syscall.Syscall6(syscall.SYS_OPENAT, uintptr(dirFD),
		uintptr(unsafe.Pointer(p)), uintptr(tempFlags), uintptr(indexFileMode), 0, 0)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

// renameOverwrite moves one name onto another inside the same directory and replaces
// whatever is there. This is the one rename in the program that overwrites a destination
// (FR-45): --fsck --compact swaps the compacted journal in over the old one, and the old
// one is exactly what has to go. Everything else that moves a name is renameNoReplace.
//
// The overwrite is the reason this call is narrow: it is relative to two descriptors of
// one directory, it takes the flag word as the literal 0 at the call site, and the
// discipline rule (D3-35) allows exactly one such call in the program, here. What the
// caller swaps is decided in fsckops.go under the journal's flock, and the commit point
// of the whole compaction is this call: before it the old journal is intact, after it
// the new one is.
func renameOverwrite(dirFD int, oldName, newName string) error {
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
	_, _, errno := syscall.Syscall6(sysRenameat2, uintptr(dirFD),
		uintptr(unsafe.Pointer(op)), uintptr(dirFD), uintptr(unsafe.Pointer(np)),
		0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// openatReadOnly opens an existing file inside a directory for reading and refuses
// a symbolic link (FR-27, FR-44). No destructive bit: reading the journal cannot
// change it.
func openatReadOnly(dirFD int, name string) (int, error) {
	const readOnlyFlags = syscall.O_RDONLY | syscall.O_NOFOLLOW
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return -1, err
	}
	fd, _, errno := syscall.Syscall6(syscall.SYS_OPENAT, uintptr(dirFD),
		uintptr(unsafe.Pointer(p)), uintptr(readOnlyFlags), 0, 0, 0)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

// openatExistingJournal opens the same append-only handle without creating a journal.
// This is entry `sys_linux.go:O_APPEND|O_RDWR#3` in dev/allowlist.md.
func openatExistingJournal(dirFD int, name string) (int, error) {
	return syscall.Openat(dirFD, name, syscall.O_RDWR|syscall.O_APPEND|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
}

// flockExclusive takes the writer lock of the journal (FR-43). It blocks until the
// lock is free; closing the descriptor releases it, which is why there is no unlock
// function left to forget.
func flockExclusive(fd int) error {
	return syscall.Flock(fd, syscall.LOCK_EX)
}

// fsyncFD flushes a file to the device (FR-42: the staged record has to be on disk
// before the move happens).
func fsyncFD(fd int) error {
	return syscall.Fsync(fd)
}

// writeFD loops over short writes. An error after a partial write may still leave
// part of the buffer on disk; the next journal append must handle that tail.
func writeFD(fd int, buf []byte) (int, error) {
	written := 0
	for written < len(buf) {
		n, err := syscall.Write(fd, buf[written:])
		if n < 0 {
			n = 0
		}
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, syscall.EIO
		}
	}
	return written, nil
}
