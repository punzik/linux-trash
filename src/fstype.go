package main

import "fmt"

// Filesystem classification for FR-22 (pseudo filesystems must not host a trash
// directory) and for the sticky-bit warning on filesystems without Unix
// permissions (vfat/exfat).
//
// Two signals exist and they are not equally good:
//
//   - the filesystem name in /proc/self/mountinfo is authoritative and exact;
//   - f_type from statfs(2) is a magic number that has to be mapped by hand, and
//     on this kernel devtmpfs reports TMPFS_MAGIC (0x1021994), so it cannot be
//     told apart from an ordinary tmpfs by f_type at all.
//
// So the name from mountinfo is the primary signal and f_type is the fallback for
// the FR-20 path where mountinfo is unavailable. Two consequences are recorded in
// FR-22 (rev.6) rather than hidden here:
//
//   - in the fallback devtmpfs looks exactly like tmpfs, so it is allowed. The
//     other entries of the FR-22 list all have distinct magics;
//   - the list is closed, so devpts, hugetlbfs, nsfs, fuse and overlay are treated
//     as ordinary filesystems and may host a trash directory.
//
// The magics below were read with statfs(2) on the machine used for development
// (Linux 6.18.42) for every filesystem mounted there, and are annotated with
// where they were measured. Where a filesystem could not be mounted here, the
// value is the one from the kernel headers and is marked "kernel".

const (
	magicProc       = 0x9fa0
	magicSysfs      = 0x62656572
	magicDevtmpfs   = 0x1021994 // measured: equals TMPFS_MAGIC on this kernel
	magicTmpfs      = 0x1021994
	magicCgroup2    = 0x63677270 // measured
	magicCgroup     = 0x27e0eb   // kernel: CGROUP_SUPER_MAGIC (cgroup v1, not mounted here)
	magicPstore     = 0x6165676c // measured; the kernel constant is 0x6165676c30300000
	magicPstoreFull = 0x6165676c30300000
	magicSecurityfs = 0x73636673 // measured
	magicEfivarfs   = 0xde5e81e4 // measured
	magicBpf        = 0xcafe4a11 // measured
	magicBpfAlt1    = 0xcafe9505 // kernel: BPF_MAGIC_1
	magicBpfAlt2    = 0xcafe8081 // kernel: BPF_MAGIC_2
	magicTracefs    = 0x74726163 // measured
	magicDebugfs    = 0x64626720 // measured
	magicConfigfs   = 0x62656570 // measured
	magicMqueue     = 0x19800202 // measured
	magicFusectl    = 0x65735543 // measured
	magicAutofs     = 0x0187     // kernel: AUTOFS_SUPER_MAGIC (not mounted here)
	magicBinfmtMisc = 0x42494e4d // kernel: BINFMISC_MAGIC (not mounted here)
	magicRamfs      = 0x858458f6 // measured
	magicVfat       = 0x4d44     // measured
	magicExfat      = 0x1372     // kernel: EXFAT_SUPER_MAGIC (not mounted here)
)

// The FR-22 lists are functions, not package-level maps: NFR-9 allows global state
// only in main.go, and a map a stray assignment could edit is state even when nobody
// means to edit it. These are consulted once per operand, so a switch costs nothing a
// caller can notice (R7-6).
//
// fsNameForMagic gives the name printed in the FR-22 diagnostic for a pseudo-filesystem
// magic number. The set is exactly the one FR-22 fixes; filesystems that are not on it
// (hugetlbfs, nsfs, overlay, fuse) are deliberately absent, so they are treated as
// ordinary filesystems.
func fsNameForMagic(magic uint64) string {
	switch magic {
	case magicProc:
		return "proc"
	case magicSysfs:
		return "sysfs"
	case magicCgroup2:
		return "cgroup2"
	case magicCgroup:
		return "cgroup"
	case magicPstore, magicPstoreFull:
		return "pstore"
	case magicSecurityfs:
		return "securityfs"
	case magicEfivarfs:
		return "efivarfs"
	case magicBpf, magicBpfAlt1, magicBpfAlt2:
		return "bpf"
	case magicTracefs:
		return "tracefs"
	case magicDebugfs:
		return "debugfs"
	case magicConfigfs:
		return "configfs"
	case magicMqueue:
		return "mqueue"
	case magicFusectl:
		return "fusectl"
	case magicAutofs:
		return "autofs"
	case magicBinfmtMisc:
		return "binfmt_misc"
	case magicRamfs:
		return "ramfs"
	}
	return ""
}

// pseudoFSName reports whether mountinfo says the mount is one of the FR-22
// filesystems. Names are matched exactly, because a mountinfo entry says what the
// filesystem is without any mapping being guessed.
func pseudoFSName(name string) string {
	switch name {
	case "proc", "sysfs", "devtmpfs", "cgroup2", "cgroup", "pstore", "securityfs",
		"efivarfs", "bpf", "tracefs", "debugfs", "configfs", "mqueue", "fusectl",
		"autofs", "binfmt_misc", "ramfs":
		return name
	}
	return ""
}

// noStickyBitFSName names the filesystems whose on-disk format has no Unix
// permissions, so S_ISVTX cannot be set on the trash directory (FR-25, §8).
func noStickyBitFSName(magic uint64) string {
	switch magic {
	case magicVfat:
		return "vfat"
	case magicExfat:
		return "exfat"
	}
	return ""
}

// pseudoFSByMagic returns the FR-22 name of a pseudo filesystem, or "" when the
// magic is not on the list.
func pseudoFSByMagic(magic uint64) string { return fsNameForMagic(magic) }

// pseudoFSByName returns the name when mountinfo says the mount is one of the FR-22
// filesystems.
func pseudoFSByName(name string) string { return pseudoFSName(name) }

// stickyBitUnsupported reports whether the filesystem simply ignores S_ISVTX,
// together with the name to use in the one-time warning (FR-25, §8).
func stickyBitUnsupported(magic uint64) (string, bool) {
	name := noStickyBitFSName(magic)
	return name, name != ""
}

// describeMagic is only used in diagnostics and tests, to make a magic number
// readable in a failure message.
func describeMagic(magic uint64) string { return fmt.Sprintf("0x%x", magic) }

// nameLimitForDirectory returns the longest file name the file system holding dir
// accepts (FR-31). statfs is the only source for this: a path component may be
// longer than the limit of the file system it lands on, and rename reports the
// error only after the work is done.
func nameLimitForDirectory(dir string) (int, error) {
	nameLen, err := statfsNameLen(dir)
	if err != nil {
		return 0, err
	}
	return nameLimitFrom(nameLen)
}
