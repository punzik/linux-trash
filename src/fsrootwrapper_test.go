package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests of the FR-20 entry point, fsRootOf. The rules themselves (longest prefix,
// the visible entry on overlapping mounts, the st_dev walk) are covered in
// mountinfo_test.go; what is covered here is the *order* — who gets asked when, and
// what the caller is told when the mount table cannot be used. That order used to
// exist only in tests, so the fallback FR-20 promises was not reachable from the
// binary at all (R7-2, R8-6).

// writeMountTable puts a synthetic table where mountinfoPath() will look for it.
func writeMountTable(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRASH_MOUNTINFO", path)
	return path
}

// sampleTable covers two filesystems and a nested mount, so a longest prefix that
// is not the longest shows up in the result.
const sampleTable = "1 0 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n" +
	"2 1 8:2 / /home rw,relatime - xfs /dev/sda2 rw\n" +
	"3 2 8:3 / /home/user/data rw,relatime - btrfs /dev/sda3 rw\n"

func TestFSRootOfUsesTheMountTable(t *testing.T) {
	writeMountTable(t, sampleTable)
	got, err := fsRootOf("/home/user/data/project/x")
	if err != nil {
		t.Fatalf("fsRootOf: %v", err)
	}
	if got.root != "/home/user/data" {
		t.Errorf("root = %q, want the longest covering mount point", got.root)
	}
	if got.source != rootFromMountinfo {
		t.Errorf("source = %v, want mountinfo", got.source)
	}
	if got.entry.fsType != "btrfs" {
		t.Errorf("the covering entry was not carried along: %+v", got.entry)
	}
	// FR-21 compares this with the st_dev of the operand, and mountinfo's
	// major:minor must be the value stat() reports (see parseDev).
	if got.dev == 0 || got.dev != encodeDevForTest(8, 3) {
		t.Errorf("dev = %d, want the encoded 8:3 that stat would report", got.dev)
	}
}

// encodeDevForTest restates new_encode_dev independently of parseDev, so a mistake
// in the encoder is not compared against itself.
func encodeDevForTest(major, minor uint64) uint64 {
	return (minor & 0xff) | (major << 8) | ((minor &^ 0xff) << 12)
}

// TestFSRootOfFallsBackWhenMountinfoIsUnusable is the gate item of substage 1b: an
// unreachable table must reach the fallback, not produce "no mount point covers".
// Before this entry point existed the fallback was dead code in the binary.
func TestFSRootOfFallsBackWhenMountinfoIsUnusable(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name  string
		table func(t *testing.T)
	}{
		{"missing file", func(t *testing.T) {
			t.Setenv("TRASH_MOUNTINFO", filepath.Join(t.TempDir(), "absent"))
		}},
		{"unreadable file", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mountinfo")
			if err := os.WriteFile(path, []byte(sampleTable), 0o000); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TRASH_MOUNTINFO", path)
		}},
		{"empty table", func(t *testing.T) { writeMountTable(t, "") }},
		{"only blank lines", func(t *testing.T) { writeMountTable(t, "\n   \n") }},
		{"corrupted line", func(t *testing.T) {
			writeMountTable(t, "1 0 not-a-dev / / rw - ext4 /dev/sda rw\n")
		}},
		{"table that covers nothing", func(t *testing.T) {
			writeMountTable(t, "1 0 8:1 / /srv rw,relatime - ext4 /dev/sda1 rw\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.table(t)
			got, err := fsRootOf(dir)
			if err != nil {
				t.Fatalf("fsRootOf(%q) with an unusable table: %v", dir, err)
			}
			if got.source != rootFromDevice {
				t.Errorf("source = %v, want the st_dev fallback", got.source)
			}
			if got.entry.fsType != "" {
				t.Errorf("the fallback invented a mount entry: %+v", got.entry)
			}
			// The answer must be the same one the walk gives on its own, and it
			// must be a real ancestor of the operand on the same device.
			want, err := fsRootByDevice(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got.root != want {
				t.Errorf("root = %q, want %q (the st_dev walk)", got.root, want)
			}
			if !isPathPrefix(got.root, dir) {
				t.Errorf("root %q does not cover %q", got.root, dir)
			}
		})
	}
}

// TestFSRootOfFallbackStartsFromAFileOperand walks the fallback from a *file*: the
// answer has to be the directory that will host the basket, never the operand
// itself. The walk compares st_dev component by component, and a file shares the
// st_dev of its directory, so the first step has to move up.
func TestFSRootOfFallbackStartsFromAFileOperand(t *testing.T) {
	t.Setenv("TRASH_MOUNTINFO", filepath.Join(t.TempDir(), "absent"))
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := fsRootOf(file)
	if err != nil {
		t.Fatal(err)
	}
	if got.source != rootFromDevice {
		t.Fatalf("source = %v, want st_dev", got.source)
	}
	if got.root == file {
		t.Errorf("the operand itself was returned as the filesystem root: %q", got.root)
	}
	want, err := fsRootByDevice(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.root != want {
		t.Errorf("root = %q, want %q (the same answer as for the containing directory)", got.root, want)
	}
	st, err := lstatPath(file)
	if err != nil {
		t.Fatal(err)
	}
	if got.dev != st.Dev {
		t.Errorf("dev = %d, want the operand's st_dev %d (FR-21)", got.dev, st.Dev)
	}
}

func TestFSRootOfRefusesANonCanonicalPath(t *testing.T) {
	// The table claims everything lives under /home/user/data: if the path were
	// checked after the table were read, a non-canonical path would still get an
	// answer built from text comparison (FR-20, R4-6).
	writeMountTable(t, sampleTable)
	for _, path := range []string{"relative/x", "/home/../home/user/x", "/home//user/x", "/home/./user/x"} {
		got, err := fsRootOf(path)
		if err == nil {
			t.Errorf("fsRootOf(%q) = %+v, want a refusal", path, got)
			continue
		}
		if !strings.Contains(err.Error(), "canonical") && !strings.Contains(err.Error(), "not absolute") {
			t.Errorf("fsRootOf(%q) error = %q, want the canonical-path contract", path, err)
		}
		if got != (fsRootSelection{}) {
			t.Errorf("fsRootOf(%q) returned %v together with an error", path, got)
		}
	}
}

func TestFSRootOfReportsBothFailures(t *testing.T) {
	// A missing path and an unusable table: the caller has to be able to tell that
	// the fallback was attempted too, or it will report a mount-table problem for
	// what is really a missing operand.
	table := writeMountTable(t, "1 0 nope / / rw - ext4 /dev/sda rw\n")
	_, err := fsRootOf(filepath.Join(t.TempDir(), "absent"))
	if err == nil {
		t.Fatal("fsRootOf of a missing path succeeded")
	}
	for _, want := range []string{table, "st_dev"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestFSRootOfAgreesWithTheKernelTable is AC-8 in miniature on this machine: for a
// live path the entry point must pick the root the parsed kernel table says, and
// the dev it reports must be the operand's own st_dev (FR-21).
func TestFSRootOfAgreesWithTheKernelTable(t *testing.T) {
	t.Setenv("TRASH_MOUNTINFO", "")
	dir := t.TempDir()
	entries, err := readMountTable(mountinfoPath())
	if err != nil {
		t.Skipf("no kernel mount table here: %v", err)
	}
	want, err := fsRootFor(dir, entries)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fsRootOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.source != rootFromMountinfo {
		t.Errorf("source = %v, want mountinfo when the kernel table is readable", got.source)
	}
	if got.root != want.mountPoint {
		t.Errorf("root = %q, want %q from the kernel table", got.root, want.mountPoint)
	}
	st, err := lstatPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.dev != st.Dev {
		t.Errorf("root dev = %d, operand st_dev = %d: FR-21 would call this cross-device",
			got.dev, st.Dev)
	}
}

// TestFSRootOfFallbackModeStaysOnTheDevice closes the loop the other way: in the
// fallback the reported dev must still be the operand's st_dev, because that is the
// only evidence FR-21 has left without a mount table.
func TestFSRootOfFallbackModeStaysOnTheDevice(t *testing.T) {
	t.Setenv("TRASH_MOUNTINFO", filepath.Join(t.TempDir(), "absent"))
	dir := t.TempDir()
	got, err := fsRootOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.source != rootFromDevice {
		t.Fatalf("source = %v, want st_dev", got.source)
	}
	st, err := lstatPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.dev != st.Dev {
		t.Errorf("root dev = %d, operand st_dev = %d", got.dev, st.Dev)
	}
}
