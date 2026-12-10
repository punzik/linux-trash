package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// FR-60 (AC-29), substages 7a and 7b: which filesystems a listing covers, the basket of
// each, and what the printer says about several of them.
//
// The enumeration is tested against a fixture table rather than the machine's own, for
// the reason AC-29 states: which filesystems a developer happens to have mounted must not
// decide whether the test passes. The live half — a real table, real mounts — belongs to
// the namespace run of 7b, not to these.
//
// They call the functions directly instead of running the binary: the option that reaches
// this code lands in 7c, and a test that ran the binary now would be testing a command
// line that does not exist. The end-to-end half of AC-29 is written with it.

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
	var dir uint32 = syscall.S_IFDIR | 0o755
	fake := func(path string) (syscall.Stat_t, error) {
		switch path {
		case "/":
			return syscall.Stat_t{Dev: 8, Ino: 2, Mode: dir}, nil
		case "/srv/data":
			// The same directory as "/": a bind mount, which is one basket with two doors.
			return syscall.Stat_t{Dev: 8, Ino: 2, Mode: dir}, nil
		case "/var":
			return syscall.Stat_t{Dev: 8, Ino: 3, Mode: dir}, nil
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

// TestDedupeFilesystemMountsSkipsMountedFiles is the rule the live listing taught: a
// bind-mounted *file* (/etc/hostname, /proc/interrupts) is a mount point that cannot hold
// a basket, and the run says nothing about it. A warning per bind-mounted file would be
// noise on every container, and treating it as unreadable would fail a run that listed
// every basket there is.
func TestDedupeFilesystemMountsSkipsMountedFiles(t *testing.T) {
	entries := []mountEntry{{mountPoint: "/"}, {mountPoint: "/etc/hostname"}}
	fake := func(path string) (syscall.Stat_t, error) {
		if path == "/etc/hostname" {
			return syscall.Stat_t{Dev: 8, Ino: 9, Mode: uint32(syscall.S_IFREG) | 0o644}, nil
		}
		return syscall.Stat_t{Dev: 8, Ino: 2, Mode: syscall.S_IFDIR | 0o755}, nil
	}

	mounts, failed := dedupeFilesystemMounts(entries, fake)
	if len(mounts) != 1 || mounts[0] != "/" {
		t.Errorf("dedupe kept %v, want [/]", mounts)
	}
	if len(failed) != 0 {
		t.Errorf("a mounted file was reported as unreadable: %v", failed)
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

// The output of FR-60 (7b): what the printer says when a listing covers more than one
// filesystem. These are unit tests of the printer rather than runs of the binary, because
// the option that reaches them lands in 7c; the end-to-end half of AC-29 is written there.

// listBasketOf is a basket with n objects of one byte each, at a path a test can name.
func listBasketOf(mountPoint string, n int) fsBasket {
	items := make([]listItem, 0, n)
	for i := 0; i < n; i++ {
		items = append(items, listItem{id: fmt.Sprintf("id-%d", i), src: "/src/one.txt", size: 1, state: stateTrashed})
	}
	return fsBasket{mountPoint: mountPoint, uidPath: mountPoint + "/" + trashDirName + "/1000",
		items: items, free: 4096}
}

// TestWriteListAllTablePrintsOneBasketAsToday is FR-60's rule that a listing of one
// filesystem is the listing `--list` prints today. It is checked by comparison rather
// than by a literal: the printer of the single-filesystem case is the code that already
// ships, and a test that spelled the bytes out would keep passing when the two drift.
func TestWriteListAllTablePrintsOneBasketAsToday(t *testing.T) {
	only := listBasketOf("/srv/data", 2)
	// A filesystem with no basket of its own is skipped, so this is a listing of one.
	baskets := []fsBasket{
		{mountPoint: "/proc", uidPath: "/proc/" + trashDirName + "/1000", absent: true, free: 0},
		only,
	}

	var all bytes.Buffer
	writeListAllTable(baskets, &all)
	var one bytes.Buffer
	writeListTable(only.items, only.uidPath, only.free, &one)

	if all.String() != one.String() {
		t.Errorf("a listing of one filesystem does not match today's output:\nall:\n%s\none:\n%s", all.String(), one.String())
	}
	if strings.Contains(all.String(), "/proc") {
		t.Errorf("a filesystem with no basket of its own is named in the output:\n%s", all.String())
	}
}

// TestWriteListAllTableTotalsSeveralBaskets is the shape FR-60 fixes for several
// filesystems: one header, one line of D-19 per basket, and a total at the end. The
// negative half matters too — a total that repeated the line above it for a single
// filesystem would say the same thing twice.
func TestWriteListAllTableTotalsSeveralBaskets(t *testing.T) {
	baskets := []fsBasket{listBasketOf("/srv/data", 2), listBasketOf("/var", 3)}

	var out bytes.Buffer
	writeListAllTable(baskets, &out)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	// One header, one block per basket (its rows and its line of D-19), one total.
	if want := 1 + (2 + 1) + (3 + 1) + 1; len(lines) != want {
		t.Fatalf("printed %d lines, want %d:\n%s", len(lines), want, out.String())
	}
	if lines[0] != "ID  DATE(UTC)  TYPE  SIZE  SOURCE" {
		t.Errorf("the header is not printed once and first: %q", lines[0])
	}
	summary := 0
	for _, line := range lines[1 : len(lines)-1] {
		if strings.Contains(line, "trash: ") {
			summary++
			if summary == 1 && !strings.Contains(line, "/srv/data") {
				t.Errorf("the first line of D-19 does not name its basket: %q", line)
			}
			if summary == 2 && !strings.Contains(line, "/var") {
				t.Errorf("the second line of D-19 does not name its basket: %q", line)
			}
		}
	}
	if summary != 2 {
		t.Errorf("found %d lines of D-19, want one per basket:\n%s", summary, out.String())
	}
	want := "5 entries, 5 bytes, 2 baskets"
	if lines[len(lines)-1] != want {
		t.Errorf("the last line is %q, want %q", lines[len(lines)-1], want)
	}

	var single bytes.Buffer
	writeListAllTable([]fsBasket{listBasketOf("/srv/data", 2)}, &single)
	if strings.Contains(single.String(), "baskets") {
		t.Errorf("a listing of one filesystem carries a total of several:\n%s", single.String())
	}
}

// TestWriteListAllTablePrintsNothingWhenNoBasketHasObjects is the other half of FR-60's
// rule about a filesystem without a basket: when none of them has one, the run says
// nothing rather than printing a header over a summary that names a basket nobody listed.
func TestWriteListAllTablePrintsNothingWhenNoBasketHasObjects(t *testing.T) {
	var out bytes.Buffer
	writeListAllTable([]fsBasket{
		{mountPoint: "/proc", uidPath: "/proc/x", absent: true, free: 0},
		{mountPoint: "/sys", uidPath: "/sys/x", absent: true, free: 0},
	}, &out)
	if out.Len() != 0 {
		t.Errorf("a listing with no basket printed %q", out.String())
	}
}

// TestWriteListAllJSONKeepsTheStreamsFormat is FR-60's promise that `--json` does not
// change: the same objects, each naming the basket it came from. Checked per line rather
// than as a whole, because the point is that a reader groups by the field and not by the
// order of the baskets.
func TestWriteListAllJSONKeepsTheStreamsFormat(t *testing.T) {
	baskets := []fsBasket{listBasketOf("/srv/data", 1), listBasketOf("/var", 1)}

	var out bytes.Buffer
	var stderr bytes.Buffer
	if code := writeListAllJSON(baskets, &out, &stderr); code != exitOK {
		t.Fatalf("writeListAllJSON exit = %d, stderr %q", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("printed %d lines, want one object per basket:\n%s", len(lines), out.String())
	}
	for i, b := range baskets {
		var rec map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &rec); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		trash, _ := rec["trash"].(string)
		if trash != b.uidPath {
			t.Errorf("line %d names the basket %q, want %q", i, trash, b.uidPath)
		}
	}
}

// The end-to-end half of AC-29 (7c): the option through the command line, on a fixture
// table. Two "filesystems" here are two directories the table declares as roots, which is
// what the fixture is for — the objects, the journals and the baskets are the real ones
// the program writes, and only the mount table is invented. The live half, two real
// mounts, is the namespace run of 7d.

// declareFS writes a mount table in which every path given is a filesystem root.
func declareFS(t *testing.T, paths ...string) {
	t.Helper()
	st, err := lstatPath(paths[0])
	if err != nil {
		t.Fatalf("stat %s: %v", paths[0], err)
	}
	var table strings.Builder
	for i, p := range paths {
		fmt.Fprintf(&table, "%d 0 %s / %s rw,relatime - ext4 /dev/sda1 rw\n",
			i+1, devString(st.Dev), escapeMountPath(p))
	}
	writeMountTable(t, table.String())
}

// TestAC29AllFsListsEveryFilesystemsBasket is AC-29's first sentence: a listing that
// covers every filesystem shows what each of them holds, and the last line counts the
// baskets. The negative halves are the other two sentences of the same AC: `--list --all`
// still answers for one filesystem, and a filesystem without a basket contributes nothing.
func TestAC29AllFsListsEveryFilesystemsBasket(t *testing.T) {
	s := newListScratch(t)
	second := filepath.Join(s.root, "second")
	if err := os.Mkdir(second, 0o755); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(s.root, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}

	// The second filesystem gets its basket by the program's own move, so its journal is
	// the one the program writes and not a fixture written by hand.
	declareFS(t, second)
	writeFile(t, filepath.Join(second, "three.txt"))
	moveTo(t, second, "three.txt")

	declareFS(t, s.root, second, empty)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--list", "--all-fs")
	if code != exitOK {
		t.Fatalf("--list --all-fs exit = %d, stderr %q", code, errOut)
	}
	for _, want := range []string{"one.txt", "three.txt", "2 baskets"} {
		if !strings.Contains(out, want) {
			t.Errorf("--list --all-fs does not name %s:\n%s", want, out)
		}
	}
	if !strings.Contains(out, second) || !strings.Contains(out, s.root) {
		t.Errorf("the listing does not name both baskets:\n%s", out)
	}
	if strings.Contains(out, empty) {
		t.Errorf("a filesystem with no basket of its own is named:\n%s", out)
	}

	// `--all` is unchanged by FR-60: one filesystem, one line of D-19, no total.
	code, narrow, errOut := runFrom(t, s.x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
	}
	if strings.Contains(narrow, "baskets") || strings.Contains(narrow, "three.txt") {
		t.Errorf("--list --all reached past its own filesystem:\n%s", narrow)
	}
	if strings.Count(narrow, "trash: ") != 1 {
		t.Errorf("--list --all printed %d lines of D-19, want one:\n%s",
			strings.Count(narrow, "trash: "), narrow)
	}
}

// TestAC29AllFsFailsWhenAFilesystemIsUnreadable is the second half of AC-29: the rest of
// the listing is printed and the run still fails, because a filesystem went unlisted and
// a script has to be able to tell.
func TestAC29AllFsFailsWhenAFilesystemIsUnreadable(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	gone := filepath.Join(s.root, "gone")
	declareFS(t, s.root, gone)

	code, out, errOut := runFrom(t, s.x, "--list", "--all-fs")
	if code == exitOK {
		t.Errorf("--list --all-fs exited 0 with an unreadable filesystem:\n%s", out)
	}
	if !strings.Contains(out, "one.txt") {
		t.Errorf("the listing did not print the filesystem it could read:\n%s", out)
	}
	if !strings.Contains(errOut, gone) {
		t.Errorf("the unreadable mount point %s is not named on stderr: %q", gone, errOut)
	}
}
