package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// FR-60 (AC-29), substep 7a: which filesystems a listing covers, and the basket of each.
//
// The enumeration is tested against a fixture table rather than the machine's own, for
// the reason AC-29 states: which filesystems a developer happens to have mounted must not
// decide whether the test passes. The live half — a real table, real mounts — belongs to
// the namespace run of 7b, not to these.
//
// These tests are unit tests of the reading half, so they call the functions directly
// instead of running the binary: nothing is wired into listMode yet, and a test that ran
// the binary here would be testing a command line that does not exist.

// statOf maps mount points to the device and inode they answer with. The zero Stat_t with
// an error stands for a mount point that is gone: the stale mount of a network
// filesystem whose directory no longer exists, which is the case FR-60 says to name.
func statOf(dev, ino uint64, gone bool) func(string) (syscall.Stat_t, error) {
	return func(path string) (syscall.Stat_t, error) {
		if gone {
			return syscall.Stat_t{}, syscall.ENOENT
		}
		return syscall.Stat_t{Dev: dev, Ino: ino}, nil
	}
}

// TestDedupeFilesystemMountsKeepsOnePerFilesystem pins the rule that makes the listing one
// basket per *filesystem*: a filesystem mounted at two points is listed once, under the
// path the table lists first, and the count in the summary is the number of baskets
// rather than the number of mount points. The negative half matters as much as the
// positive one — a listing that kept every mount point would show the same object twice
// and still pass a test that only looked for the object.
func TestDedupeFilesystemMountsKeepsOnePerFilesystem(t *testing.T) {
	// Sorted the way listFilesystems sorts before it deduplicates: the order is part of
	// the rule, because "first" is what decides which of two paths names the basket.
	entries := []mountEntry{
		{mountPoint: "/"},
		{mountPoint: "/gone"},
		{mountPoint: "/srv/data"},
		{mountPoint: "/var"},
	}
	fake := func(path string) (syscall.Stat_t, error) {
		switch path {
		case "/":
			return syscall.Stat_t{Dev: 8, Ino: 2}, nil
		case "/srv/data":
			// The same directory as "/": a bind mount, which is one basket with two doors.
			return syscall.Stat_t{Dev: 8, Ino: 2}, nil
		case "/var":
			return syscall.Stat_t{Dev: 8, Ino: 3}, nil
		case "/gone":
			return syscall.Stat_t{}, syscall.ENOENT
		}
		return syscall.Stat_t{}, fmt.Errorf("no such mount point %s", path)
	}

	mounts, failed := dedupeFilesystemMounts(entries, fake)
	if len(mounts) != 2 {
		t.Fatalf("dedupe kept %d mount points, want 2: %v", len(mounts), mounts)
	}
	if mounts[0] != "/" || mounts[1] != "/var" {
		t.Errorf("dedupe kept %v, want the first path of each filesystem in print order", mounts)
	}
	if len(failed) != 1 || failed[0] != "/gone" {
		t.Errorf("dedupe reported %v as unreadable, want [/gone]", failed)
	}
}

// TestListFilesystemsRefusesAnUnusableTable is FR-60's answer when there is no table: the
// FR-20 fallback is not used here, because the device rule names one filesystem and the
// question asks for all of them. An empty table is refused with it — it parses, and it
// names no mount point, so a listing built on it would be empty with exit 0.
func TestListFilesystemsRefusesAnUnusableTable(t *testing.T) {
	t.Setenv("TRASH_MOUNTINFO", filepath.Join(t.TempDir(), "absent"))
	if _, _, err := listFilesystems(io.Discard); err == nil {
		t.Error("an unreadable mount table was accepted as an empty listing")
	}

	writeMountTable(t, "")
	_, degraded, err := listFilesystems(io.Discard)
	if err == nil {
		t.Error("an empty mount table was accepted as an empty listing")
	}
	if degraded {
		t.Error("an unusable table is an error of its own, not a partially listed run")
	}
}

// TestReadFSBasketsListsEachFilesystemsBasket reads what the enumeration names, and it is
// also where the print order is pinned: the fixture's table lists its mount points in an
// order the listing does not print them in, so a run that followed the table instead of
// FR-60's rule would fail here. Four cases share the one table:
//
//   - the filesystem itself, whose basket holds what the program moved into it;
//   - two directories of that filesystem with no basket of their own — an absent basket is
//     a fact about the filesystem and the summary reports N=0 for it;
//   - a directory whose `.trash` is a regular file: the basket is there and cannot be
//     read, which FR-60 answers with a line on stderr and the rest of the listing;
//   - a mount point that is gone, the stale mount of a network filesystem.
func TestReadFSBasketsListsEachFilesystemsBasket(t *testing.T) {
	s := newListScratch(t)
	for _, name := range []string{"one.txt", "two.txt"} {
		writeFile(t, filepath.Join(s.x, name))
		moveTo(t, s.x, name)
	}

	adir := filepath.Join(s.root, "adir")
	zdir := filepath.Join(s.root, "zdir")
	bad := filepath.Join(s.root, "bad")
	gone := filepath.Join(s.root, "gone")
	for _, dir := range []string{adir, zdir, bad} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bad, trashDirName), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := lstatPath(s.root)
	if err != nil {
		t.Fatalf("stat %s: %v", s.root, err)
	}
	line := func(id, mountPoint string) string {
		return fmt.Sprintf("%s 0 %s / %s rw,relatime - ext4 /dev/sda1 rw\n",
			id, devString(st.Dev), escapeMountPath(mountPoint))
	}
	// The table order is the reverse of the order FR-60 prints.
	writeMountTable(t, line("1", gone)+line("2", zdir)+line("3", bad)+line("4", adir)+line("5", s.root))

	var stderr bytes.Buffer
	baskets, degraded, err := readFSBaskets(&stderr)
	if err != nil {
		t.Fatalf("readFSBaskets: %v (stderr %q)", err, stderr.String())
	}
	if !degraded {
		t.Error("a mount point that cannot be read did not make the run degraded")
	}
	for _, want := range []string{gone, bad} {
		if !bytes.Contains(stderr.Bytes(), []byte(want)) {
			t.Errorf("%s is not named on stderr: %q", want, stderr.String())
		}
	}

	// Print order, which is the mount points sorted and not the order the table lists
	// them: the filesystem itself, then its two directories without a basket. The two
	// that cannot be read are absent from it rather than in it with a hole.
	want := []string{s.root, adir, zdir}
	if len(baskets) != len(want) {
		t.Fatalf("readFSBaskets returned %d baskets, want %d: %+v", len(baskets), len(want), baskets)
	}
	for i, path := range want {
		if baskets[i].mountPoint != path {
			t.Errorf("basket %d is %s, want %s (order %+v)", i, baskets[i].mountPoint, path, baskets)
		}
	}

	for _, want := range []string{"one.txt", "two.txt"} {
		found := false
		for _, it := range baskets[0].items {
			// The basket directory names an object <stamp>-<name>, so the name the user
			// moved is matched inside the id rather than against it.
			if strings.Contains(it.id, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("the basket of %s does not hold %s: %+v", s.root, want, baskets[0].items)
		}
	}
	if baskets[0].absent {
		t.Errorf("the basket of %s was moved into it and reads as absent", s.root)
	}
	if baskets[0].free <= 0 {
		t.Errorf("free space of %s is %d, want a measured value", s.root, baskets[0].free)
	}
	for _, b := range baskets[1:] {
		if !b.absent || len(b.items) != 0 {
			t.Errorf("%s has no basket of its own and reads as %+v, want absent and empty", b.mountPoint, b)
		}
	}
}
