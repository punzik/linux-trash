package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The shape of the human listing (FR-50): which objects are in it, in which order, and which
// columns each line carries, plus the D-19 summary line under it. These are the checks a
// person reads with their eyes, so they are compared field by field rather than as whole
// strings — a table that changes a separator would otherwise pass by being different in a way
// no script depends on, and a column that stops carrying its value would pass a test that
// only counts lines.
// TestAC19HumanTableAndSummaryLine pins the shape FR-50 names: the header, five columns,
// and the summary of D-19 with its four fields. The rest of the file checks *which*
// objects are listed; nothing here would notice if the columns were renamed, the order of
// the fields changed or `free:` disappeared — and a reader who came to the table to find
// the size of one object would be the one to notice.
func TestAC19HumanTableAndSummaryLine(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitOK {
		t.Fatalf("--list exit = %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("--list printed %d lines, want header + one object + summary:\n%s", len(lines), out)
	}
	if lines[0] != "ID  DATE(UTC)  TYPE  SIZE  SOURCE" {
		t.Errorf("the header is not the one FR-50 names:\n%q", lines[0])
	}
	id := listIDFor(t, s.x, "one.txt")
	fields := strings.Split(lines[1], "  ")
	if len(fields) != 5 {
		t.Fatalf("the object line has %d two-space-separated columns, want 5:\n%q", len(fields), lines[1])
	}
	if fields[0] != id {
		t.Errorf("the first column is %q, want the basket id %q", fields[0], id)
	}
	// The DATE column is the second field of FR-50 and was not compared with anything: a
	// table that printed a constant, or nothing at all, was a green test. It has to be the
	// stamp the journal wrote, taken from the journal here rather than from the listing, so
	// that the two are not compared with each other.
	fd := openPathForIndex(t, s.uidDir)
	recs, err := readIndex(fd, io.Discard)
	if err != nil {
		t.Fatalf("read the journal of %s: %v", s.uidDir, err)
	}
	if fields[1] != recs[id].UTC {
		t.Errorf("the DATE(UTC) column is %q, the journal says %q", fields[1], recs[id].UTC)
	}
	if fields[2] != "file" {
		t.Errorf("the TYPE column is %q, want %q", fields[2], "file")
	}
	if fields[3] != "1" {
		t.Errorf("the SIZE column is %q, want the 1 byte the fixture wrote", fields[3])
	}
	if fields[4] != filepath.Join(s.x, "one.txt") {
		t.Errorf("the SOURCE column is %q, want the path the object came from", fields[4])
	}

	// The summary of D-19, parsed rather than matched by eye: the entry count, the byte
	// total, the basket the listing read, and the space it has. `free:` is checked to be a
	// number, because `?` there means the measurement failed — which is a different
	// answer, and belongs to a filesystem that will not answer, not to this one.
	// Split by hand rather than with Sscanf: the basket path is free text with no spaces
	// guaranteed absent from it, and a `%s` in a scanf format swallows the rest of the
	// line, which would make the last two fields a test of the scanner instead.
	const entriesTail = " entries, "
	const bytesTail = " bytes, trash: "
	const freeLabel = ", free: "
	head, rest, ok := strings.Cut(lines[2], entriesTail)
	if !ok {
		t.Fatalf("the summary does not start with the count of D-19: %q", lines[2])
	}
	entries, err := strconv.ParseUint(head, 10, 64)
	if err != nil {
		t.Fatalf("the entry count is %q: %q", head, lines[2])
	}
	head, rest, ok = strings.Cut(rest, bytesTail)
	if !ok {
		t.Fatalf("the summary has no byte total: %q", lines[2])
	}
	bytes, err := strconv.ParseUint(head, 10, 64)
	if err != nil {
		t.Fatalf("the byte total is %q: %q", head, lines[2])
	}
	trash, free, ok := strings.Cut(rest, freeLabel)
	if !ok {
		t.Fatalf("the summary has no `free:` field: %q", lines[2])
	}
	if entries != 1 || bytes != 1 {
		t.Errorf("the summary counted %d entries / %d bytes, want 1 / 1: %q", entries, bytes, lines[2])
	}
	if trash != s.uidDir {
		t.Errorf("the summary names %q as the basket, want %q", trash, s.uidDir)
	}
	// `free:` is checked to be a number, because `?` there means the measurement failed —
	// a different answer, and one that belongs to a filesystem that will not answer.
	if _, err := strconv.ParseUint(free, 10, 64); err != nil {
		t.Errorf("`free:` is %q rather than a number: %q", free, lines[2])
	}
}

// TestAC19OrdersEntriesBytewise pins the order of the listing. NFR-8 asks for byte-wise
// ordering, and nothing pinned it: removing the sort left the suite green, because the order
// the basket hands back is the order a map was iterated in, and on a lucky run that order
// already is the sorted one. A test that lists once therefore passes against a build that
// never sorted anything, which is the kind of green this project counts as a lie.
//
// The fixture writes the journal itself — five ids differing only in the name part, which is
// where the byte order lives, in an order that is not the sorted one. Two guards make the
// assertion mean something rather than almost always mean it. The first fails the *fixture*
// if the order written down ever becomes the sorted order. The second asks more: that the
// sorted order be no rotation of the written order either, because an unsorted printer iterates
// a small map as a rotation of insertion, and a sorted list that merely *looks* shuffled by
// starting at the second key still beats such a mutant. The listing is taken three times for
// the same reason: one listing is one draw, three are three.
//
// The source paths are deliberately ordered differently from the ids. Sorting by `src` rather
// than by id is a different rule, and if the two orders coincided here the test would keep
// passing on it; they are made to disagree so that the rule under test is the one named in
// NFR-8.
func TestAC19OrdersEntriesBytewise(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// One second for all five: with different seconds the timestamp prefix would sort the
	// ids on its own, and the name part — the only part where byte order can differ from
	// the order of writing — would never be exercised.
	stamp := "261204120000"
	written := []string{stamp + "-b.txt", stamp + "-A.txt", stamp + "-_c.txt", stamp + "-a.txt", stamp + "-Z.txt"}
	// The source directory of each object, in the order above. The names are chosen so that
	// sorting these paths gives an order different from sorting the ids.
	sources := []string{"zulu", "yankee", "xray", "whiskey", "victor"}

	sorted := append([]string{}, written...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	n := len(written)
	for shift := 0; shift < n; shift++ {
		rotation := make([]string, n)
		copy(rotation, written[shift:])
		copy(rotation[n-shift:], written[:shift])
		if strings.Join(rotation, " ") == strings.Join(sorted, " ") {
			t.Fatalf("the fixture is useless: the byte order is rotation %d of the order it wrote: %q",
				shift, written)
		}
	}

	for i, id := range written {
		object := filepath.Join(s.uidDir, id)
		if err := os.WriteFile(object, []byte(strings.Repeat("x", i+1)), 0o600); err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(s.x, "inbox", sources[i], id[len(stamp)+1:])
		appendJournalRecord(t, s.uidDir, id, stateTrashed, src)
	}

	// The two orders must actually differ, or the paragraph above is a promise the fixture
	// does not keep.
	srcOrder := append([]string{}, sources...)
	sort.Slice(srcOrder, func(i, j int) bool { return srcOrder[i] < srcOrder[j] })
	if strings.Join(srcOrder, " ") == strings.Join(sources, " ") {
		t.Fatalf("the source paths sort in the order they were written, so sorting by `src` "+
			"would be indistinguishable from sorting by id: %q", sources)
	}

	for attempt := 1; attempt <= 3; attempt++ {
		code, out, errOut := runFrom(t, s.x, "--list", "--all", "--json")
		if code != exitOK {
			t.Fatalf("attempt %d: --list exit = %d, stderr %q", attempt, code, errOut)
		}
		var shown []string
		for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if line == "" {
				continue
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("attempt %d: record %q: %v", attempt, line, err)
			}
			shown = append(shown, rec["id"].(string))
		}
		if len(shown) != len(written) {
			t.Fatalf("attempt %d: the listing shows %d objects, the journal holds %d:\n%s",
				attempt, len(shown), len(written), out)
		}
		if strings.Join(shown, " ") != strings.Join(sorted, " ") {
			t.Errorf("attempt %d: --list order is %q, byte-wise sorted it must be %q",
				attempt, shown, sorted)
		}
	}
}

// TestAC19ScopeIsTheDirectoryNotAPrefixOfIt is about the difference between comparing the
// recorded directory with the working directory and asking whether the recorded path merely
// starts with it. FR-50 says the default scope is the records whose source directory *is* the
// working directory, and a prefix test widens that to every sibling named like a child: a
// user standing in `x` would be shown the objects of `x2` and `x-old`, and the count in the
// summary line would be about a directory they are not in.
func TestAC19ScopeIsTheDirectoryNotAPrefixOfIt(t *testing.T) {
	s := newListScratch(t)
	siblings := []string{"x2", "x-old"}
	for _, d := range siblings {
		other := filepath.Join(s.root, d)
		if err := os.Mkdir(other, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(other, "sibling.txt"))
		moveTo(t, other, "sibling.txt")
	}
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitOK {
		t.Fatalf("--list exit = %d, stderr %q", code, errOut)
	}
	if n := listObjectLines(out); n != 1 {
		t.Errorf("--list from %s shows %d objects, want the one that came from there:\n%s", s.x, n, out)
	}
	for _, d := range siblings {
		if strings.Contains(out, filepath.Join(s.root, d)) {
			t.Errorf("the listing reached the sibling %s, whose name merely starts with the working directory's:\n%s", d, out)
		}
	}
	// Through --all they must be visible: the scope narrows a listing, it does not hide
	// objects from the basket.
	code, wide, errOut := runFrom(t, s.x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
	}
	if n := listObjectLines(wide); n != 3 {
		t.Errorf("--list --all shows %d objects, want all three:\n%s", n, wide)
	}
}

// TestDirPartOfForms tests the directory rule on its own, because one of its branches cannot
// be reached through a listing: the answer for a source at the root of a filesystem is "/",
// and the only working directory that matches it is "/" itself. Reaching it from a test would
// mean standing the test process in the real root, which is a thing not to do to a filesystem
// when a table of inputs says the same thing.
func TestDirPartOfForms(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want string
	}{
		{"/srv/data/x/one.txt", "/srv/data/x"},
		{"/one.txt", "/"},
		{"one.txt", ""},
		{"", ""},
	} {
		if got := dirPartOf(tc.src); got != tc.want {
			t.Errorf("dirPartOf(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}
