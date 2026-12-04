package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// AC-19 (FR-50, FR-51): the listing of one filesystem's basket.
//
// The fixture is built by *moving* things — the program's own removal path writes the
// journal and the basket layout, so a hand-written index.jsonl would let these tests pass
// against a reader that disagrees with the writer about what the journal means. Two tests
// do write into the basket by hand, and both of them are about damage: an object the user
// deleted outside the program (`missing`) and an object the journal never heard of
// (`orphan`). That is the whole of hand-built state here.
//
// Each test declares its scratch directory as the root of a filesystem (the same trick the
// parity harness uses) so the basket lands inside the test's own temporary directory and
// leaves nothing behind: `.trash` is user data (NFR-4), and a test must not be able to
// point at a real one.

// listScratch is the basket of one test: a scratch directory that is also the root of its
// own filesystem as far as the mount table is concerned, with two working directories under
// it. The two directories are what AC-19 is about — the listing of one of them must not
// show the other's objects.
type listScratch struct {
	root   string // the declared filesystem root, and where `.trash` lands
	x, y   string
	uidDir string // <root>/.trash/<uid>, the basket directory the listing reads
}

func newListScratch(t *testing.T) listScratch {
	t.Helper()
	root := t.TempDir()
	st, err := lstatPath(root)
	if err != nil {
		t.Fatalf("stat %s: %v", root, err)
	}
	writeMountTable(t, parityMountTable(t, root, st.Dev))

	s := listScratch{
		root:   root,
		x:      filepath.Join(root, "x"),
		y:      filepath.Join(root, "y"),
		uidDir: filepath.Join(root, trashDirName, strconv.Itoa(os.Getuid())),
	}
	for _, d := range []string{s.x, s.y} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// moveTo records that names, which must already exist in the scratch, are moved by the
// program from dir. It returns the program's own output so a test can fail with the real
// diagnostic rather than a summary of it.
func moveTo(t *testing.T, dir string, names ...string) (string, string) {
	t.Helper()
	code, out, errOut := runFrom(t, dir, append([]string{"-r"}, names...)...)
	if code != exitOK {
		t.Fatalf("move from %s: exit %d, stdout %q, stderr %q", dir, code, out, errOut)
	}
	return out, errOut
}

// runFrom runs one invocation with the process working directory set to dir.
//
// This is the only reason the tests here touch the working directory at all: the default
// scope of --list is "the records whose source directory is the working directory"
// (FR-50), so the scope cannot be exercised by a path argument. No test in this package
// calls t.Parallel (grep finds none, and the 2f review recorded the same), so a restore
// after the sub-test is enough; the cleanup is registered before the chdir so a failure in
// the body cannot leave the process parked inside a directory about to be removed.
func runFrom(t *testing.T, dir string, argv ...string) (int, string, string) {
	t.Helper()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prev); err != nil {
			t.Fatalf("restore the working directory to %s: %v", prev, err)
		}
	})
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
	return runOnce(t, argv...)
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAC19ListsExactlyTheMovedObject is the first half of AC-19 and the property the rest
// of the file rests on: from x, the listing shows what was moved from x and does not show
// what was moved from y. The negative half is the one that matters — a listing that
// widened to the whole basket would still satisfy "shows the moved object".
func TestAC19ListsExactlyTheMovedObject(t *testing.T) {
	s := newListScratch(t)
	for _, name := range []string{"one.txt", "two.txt"} {
		writeFile(t, filepath.Join(s.x, name))
		moveTo(t, s.x, name)
	}
	writeFile(t, filepath.Join(s.y, "three.txt"))
	moveTo(t, s.y, "three.txt")

	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitOK {
		t.Fatalf("--list exit = %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("--list printed %d lines, want 3 objects + header + summary:\n%s", len(lines), out)
	}
	for _, want := range []string{"one.txt", "two.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("--list from x does not name %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "three.txt") {
		t.Errorf("--list from x shows an object moved from y:\n%s", out)
	}

	// The other direction, in the same test: the scope is the working directory, not the
	// last thing the user looked at.
	code, out, errOut = runFrom(t, s.y, "--list")
	if code != exitOK {
		t.Fatalf("--list from y exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "three.txt") || strings.Contains(out, "one.txt") {
		t.Errorf("--list from y shows the wrong objects:\n%s", out)
	}
}

// TestAC19AllShowsBothDirectories is the second sentence of AC-19.
func TestAC19AllShowsBothDirectories(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	writeFile(t, filepath.Join(s.y, "three.txt"))
	moveTo(t, s.x, "one.txt")
	moveTo(t, s.y, "three.txt")

	code, out, errOut := runFrom(t, s.x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
	}
	for _, want := range []string{"one.txt", "three.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("--list --all is missing %s:\n%s", want, out)
		}
	}
	// The summary counts what is listed: the object of x and the object of y, where the
	// default scope of either directory would have said one.
	if !strings.HasPrefix(lastLine(out), "2 entries") {
		t.Errorf("--list --all of two objects does not say so in the summary: %q", lastLine(out))
	}
}

// TestAC19Filters is the filter half of FR-50: an operand is an exact id or a substring of
// the source path, and --state narrows what is left.
func TestAC19Filters(t *testing.T) {
	s := newListScratch(t)
	for _, n := range []string{"report.txt", "report.bak", "notes.txt"} {
		writeFile(t, filepath.Join(s.x, n))
	}
	moveTo(t, s.x, "report.txt", "report.bak", "notes.txt")

	t.Run("substring of the source", func(t *testing.T) {
		_, out, _ := runFrom(t, s.x, "--list", "report")
		// The count of *object lines*, not of a date prefix: the id begins with the
		// day, so counting digits would tie this test to the date it runs on and to
		// whatever the scratch path happens to contain.
		if n := listObjectLines(out); n != 2 || !strings.Contains(out, "report.txt") ||
			!strings.Contains(out, "report.bak") {
			t.Errorf("the operand `report` selected %d objects, want 2:\n%s", n, out)
		}
	})

	t.Run("exact id", func(t *testing.T) {
		id := listIDs(t, s.x)[0]
		_, out, _ := runFrom(t, s.x, "--list", id)
		if n := listObjectLines(out); n != 1 || !strings.Contains(out, id) {
			t.Errorf("the operand %s selected %d objects, want 1:\n%s", id, n, out)
		}
	})

	t.Run("state narrows the scope", func(t *testing.T) {
		// Nothing here is missing, so the filter must select nothing rather than
		// widening the scope to the whole basket.
		_, out, _ := runFrom(t, s.x, "--list", "--state="+stateMissing)
		if !strings.Contains(out, "0 entries") {
			t.Errorf("--state=missing with no missing objects printed:\n%s", out)
		}
	})

	t.Run("unknown state is refused", func(t *testing.T) {
		code, out, errOut := runFrom(t, s.x, "--list", "--state=bogus")
		if code != exitFailure {
			t.Fatalf("--state=bogus exit = %d, want %d", code, exitFailure)
		}
		if out != "" {
			t.Errorf("--state=bogus printed a listing on stdout:\n%s", out)
		}
		for _, want := range []string{"invalid argument 'bogus' for '--state'", "Valid arguments are:"} {
			if !strings.Contains(errOut, want) {
				t.Errorf("--state=bogus stderr does not carry %q:\n%s", want, errOut)
			}
		}
	})
}

// --- helpers

// listIDs returns the ids the listing of dir prints, in the order it prints them.
func listIDs(t *testing.T, dir string) []string {
	t.Helper()
	_, out, _ := runFrom(t, dir, "--list", "--all")
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "-") || strings.HasPrefix(line, "ID ") || strings.HasPrefix(line, "0 entries") ||
			strings.Contains(line, " entries, ") {
			continue
		}
		ids = append(ids, strings.Fields(line)[0])
	}
	return ids
}

// listIDFor returns the basket id of one moved object by its source name.
func listIDFor(t *testing.T, dir, name string) string {
	t.Helper()
	_, out, _ := runFrom(t, dir, "--list", "--all")
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "/"+name) || strings.HasSuffix(line, "/"+name) {
			return strings.Fields(line)[0]
		}
	}
	t.Fatalf("no listing line names %s:\n%s", name, out)
	return ""
}

// listObjectLines counts the object lines of a human listing: everything that is neither
// the header nor the summary. A test that counted lines of raw output would count a name
// with a newline in it as two objects, which is the documented behaviour of the table, so
// this counts what the summary claims to count and lets the comparison be about the filter.
func listObjectLines(out string) int {
	n := 0
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "ID  DATE") || strings.Contains(line, " entries, ") {
			continue
		}
		n++
	}
	return n
}

func lineWith(haystack, needle string) string {
	for _, line := range strings.Split(haystack, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	return lines[len(lines)-1]
}

// listBasketState is a fingerprint of a basket directory and of the `.trash` above it: the
// names each holds, and for every name its mode, size, mtime and inode. It is the
// before/after pair TestListIsReadOnly compares.
//
// The mode is in the fingerprint because a listing that chmod-ed something would otherwise
// leave the directory looking untouched; the inode because a listing that replaced a file
// with another file of the same size and mtime would otherwise look the same; and the
// parent because "read-only" is a claim about the basket's parents too — `.trash` is where
// a stray mkdir would land.
func listBasketState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	for _, d := range []string{dir, filepath.Dir(dir)} {
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatalf("read %s: %v", d, err)
		}
		st, err := lstatPath(d)
		if err != nil {
			t.Fatalf("stat %s: %v", d, err)
		}
		fmt.Fprintf(&b, "%s dir mode=%o\n", filepath.Base(d), st.Mode)
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				t.Fatalf("stat %s: %v", e.Name(), err)
			}
			sys, _ := info.Sys().(*syscall.Stat_t)
			fmt.Fprintf(&b, "  %s mode=%o size=%d mtime=%s",
				e.Name(), info.Mode(), info.Size(), info.ModTime().UTC().Format("2006-01-02T15:04:05"))
			if sys != nil {
				fmt.Fprintf(&b, " i=%d", sys.Ino)
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// appendJournalRecord writes one more record for an id that is already in the journal,
// through the program's own journal writer rather than as hand-written JSON, so the reader
// is tested against the bytes the writer produces (FR-42 shape, FR-43 locking). The journal
// is a log and the last record wins, which is what makes this the way to build a specific
// state: `restored` after `trashed` to settle an object that is nevertheless still in the
// basket, `staged` after `trashed` to model the record a kill between the two phases
// leaves behind.
// The optional reason is the `err` field FR-41 gives a failed move; every existing caller
// leaves it out, which is what an ordinary record looks like.
func appendJournalRecord(t *testing.T, uidDir, id, state, src string, reason ...string) {
	t.Helper()
	j, err := openIndex(openPathForIndex(t, uidDir), os.Getuid())
	if err != nil {
		t.Fatalf("open the journal in %s: %v", uidDir, err)
	}
	defer j.close()
	if err := j.append(indexRecord{
		V: indexSchemaVersion, ID: byteString(id), Src: byteString(src),
		State: state, UTC: "2026-01-01T00:00:00Z", Type: "file", Mode: "0644",
		Err: strings.Join(reason, " "),
	}); err != nil {
		t.Fatalf("append the %s record: %v", state, err)
	}
}

// openPathForIndex opens a directory by path for the journal helpers. Test-only: the
// product keeps the descriptors it opened (FR-27), while these helpers take a path.
func openPathForIndex(t *testing.T, dir string) int {
	t.Helper()
	fd, err := openatDir(atFDCWD, dir, true)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	t.Cleanup(func() { closeFD(fd) })
	return fd
}
