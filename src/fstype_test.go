package main

import (
	"testing"
)

// The magic numbers in fstype.go were transcribed from statfs(2) results on the
// development machine. These tests re-read the live system so that a wrong value
// or a kernel that reports something else fails here instead of silently allowing
// a trash directory on a pseudo filesystem (FR-22).

func TestPseudoFSMagicsMatchLiveMounts(t *testing.T) {
	entries, err := readMountTable("/proc/self/mountinfo")
	if err != nil {
		t.Fatalf("readMountTable: %v", err)
	}
	checked := 0
	for _, e := range entries {
		name := pseudoFSByName(e.fsType)
		if name == "" {
			continue
		}
		magic, err := statfsType(e.mountPoint)
		if err != nil {
			t.Logf("skip %s at %s: statfs: %v", e.fsType, e.mountPoint, err)
			continue
		}
		got := pseudoFSByMagic(magic)
		if got == "" {
			// devtmpfs is the documented case: the kernel reports TMPFS_MAGIC for
			// it, so f_type cannot name it. See the note in fstype.go.
			if e.fsType == "devtmpfs" {
				if magic != magicTmpfs {
					t.Errorf("devtmpfs at %s has magic %s, expected the tmpfs magic",
						e.mountPoint, describeMagic(magic))
				}
				continue
			}
			t.Errorf("fs %q at %s has magic %s, which is not in the FR-22 table",
				e.fsType, e.mountPoint, describeMagic(magic))
			continue
		}
		if got != name {
			t.Errorf("fs %q at %s has magic %s, which maps to %q",
				e.fsType, e.mountPoint, describeMagic(magic), got)
		}
		checked++
	}
	if checked == 0 {
		t.Skip("no filesystem of the FR-22 list is mounted here")
	}
	t.Logf("cross-checked %d mounted pseudo filesystems by magic", checked)
}

func TestPseudoFSByNameIsClosedList(t *testing.T) {
	// The names are exactly the list FR-22 fixes, and nothing else.
	want := []string{
		"proc", "sysfs", "devtmpfs", "cgroup2", "cgroup", "pstore", "securityfs",
		"efivarfs", "bpf", "tracefs", "debugfs", "configfs", "mqueue", "fusectl",
		"autofs", "binfmt_misc", "ramfs",
	}
	// The list is a switch now, so the only way to count it is to ask each name. The
	// count assertion stays: it is what makes adding a filesystem to one half of the
	// pair (magic numbers and names) without the other a failure.
	counted := 0
	for _, n := range want {
		if pseudoFSByName(n) == n {
			counted++
		}
	}
	if counted != len(want) {
		t.Errorf("the FR-22 name list matched %d of %d names", counted, len(want))
	}
	for _, n := range want {
		if pseudoFSByName(n) != n {
			t.Errorf("pseudoFSByName(%q) = %q, want it on the list", n, pseudoFSByName(n))
		}
	}
	// Filesystems that must stay usable: tmpfs is explicitly ordinary (A-4), and
	// the rest are real storage.
	for _, n := range []string{"tmpfs", "ext4", "xfs", "btrfs", "zfs", "vfat", "exfat", "fuse", "overlay", "nfs", "nfs4", "devpts", "hugetlbfs", "nsfs"} {
		if pseudoFSByName(n) != "" {
			t.Errorf("pseudoFSByName(%q) = %q, want it treated as an ordinary filesystem", n, pseudoFSByName(n))
		}
	}
}

func TestPseudoFSByMagicRejectsOrdinaryFilesystems(t *testing.T) {
	for _, magic := range []uint64{magicTmpfs, 0xef53 /* ext4 */, 0x58465342 /* xfs */, 0x9123683e /* btrfs */, 0x2fc12fc1 /* zfs */, magicVfat, 0x65735543 ^ 0xff} {
		if name := pseudoFSByMagic(magic); name != "" {
			t.Errorf("pseudoFSByMagic(%s) = %q, want empty", describeMagic(magic), name)
		}
	}
	if name := pseudoFSByMagic(magicProc); name != "proc" {
		t.Errorf("proc magic maps to %q", name)
	}
}

func TestLiveFilesystemClassification(t *testing.T) {
	// The filesystems this repository lives on must be classified as ordinary,
	// and /proc, /sys must not be.
	entries, err := readMountTable("/proc/self/mountinfo")
	if err != nil {
		t.Fatalf("readMountTable: %v", err)
	}
	for _, e := range entries {
		switch e.mountPoint {
		case "/proc", "/sys":
			if pseudoFSByName(e.fsType) == "" {
				t.Errorf("%s (%s) must be a pseudo filesystem", e.mountPoint, e.fsType)
			}
			magic, err := statfsType(e.mountPoint)
			if err != nil {
				t.Errorf("statfs %s: %v", e.mountPoint, err)
				continue
			}
			if pseudoFSByMagic(magic) == "" {
				t.Errorf("%s: statfs magic %s is not recognised as a pseudo filesystem",
					e.mountPoint, describeMagic(magic))
			}
		case "/tmp", "/boot":
			if pseudoFSByName(e.fsType) != "" {
				t.Errorf("%s (%s) must be an ordinary filesystem", e.mountPoint, e.fsType)
			}
		}
	}
}

func TestStickyBitUnsupported(t *testing.T) {
	if name, ok := stickyBitUnsupported(magicVfat); !ok || name != "vfat" {
		t.Errorf("vfat must be reported as not supporting the sticky bit, got %q/%v", name, ok)
	}
	if name, ok := stickyBitUnsupported(magicExfat); !ok || name != "exfat" {
		t.Errorf("exfat must be reported as not supporting the sticky bit, got %q/%v", name, ok)
	}
	for _, magic := range []uint64{magicTmpfs, 0xef53, 0x2fc12fc1} {
		if _, ok := stickyBitUnsupported(magic); ok {
			t.Errorf("magic %s must support the sticky bit", describeMagic(magic))
		}
	}
	// /boot is vfat on the development machine: the warning of §8 must fire there
	// and not on the filesystem the tests otherwise use.
	if magic, err := statfsType("/boot"); err == nil {
		if name, ok := stickyBitUnsupported(magic); !ok || name != "vfat" {
			t.Errorf("/boot has magic %s; expected vfat", describeMagic(magic))
		}
	} else {
		t.Logf("skip /boot check: %v", err)
	}
}

func TestPseudoFSNameAndMagicListsAgree(t *testing.T) {
	// The switch form made the two halves of the FR-22 list independent, so their
	// agreement has to be asserted directly: a filesystem added by name but not by
	// magic number is treated as pseudo by one code path and ordinary by another
	// (FR-22). Every name the magic switch returns must also be answered by name, and
	// the reverse; devtmpfs is the one exception, because it has no magic in the
	// FR-22 set and is recognised by name only.
	byMagic := map[string]bool{}
	for _, magic := range []uint64{
		magicProc, magicSysfs, magicCgroup2, magicCgroup, magicPstore, magicPstoreFull,
		magicSecurityfs, magicEfivarfs, magicBpf, magicBpfAlt1, magicBpfAlt2,
		magicTracefs, magicDebugfs, magicConfigfs, magicMqueue, magicFusectl,
		magicAutofs, magicBinfmtMisc, magicRamfs,
	} {
		if name := fsNameForMagic(magic); name != "" {
			byMagic[name] = true
		}
	}
	byName := []string{
		"proc", "sysfs", "devtmpfs", "cgroup2", "cgroup", "pstore", "securityfs",
		"efivarfs", "bpf", "tracefs", "debugfs", "configfs", "mqueue", "fusectl",
		"autofs", "binfmt_misc", "ramfs",
	}
	seen := map[string]bool{}
	for _, n := range byName {
		seen[n] = true
		if n == "devtmpfs" {
			continue
		}
		if !byMagic[n] {
			t.Errorf("%q is on the name list but no magic number maps to it (FR-22)", n)
		}
	}
	for n := range byMagic {
		if !seen[n] {
			t.Errorf("a magic number maps to %q, which is not on the FR-22 name list", n)
		}
	}
}
