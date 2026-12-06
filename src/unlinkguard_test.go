package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// AC-24 guard: trash moves, it never deletes. Only --purge and --fsck --compact
// may remove a file (FR-30, NFR-4), so a destructive call anywhere else in the
// sources is a defect, not a style issue.
//
// The check is textual on purpose: a reviewer must see every site that could
// destroy data, and the set of files allowed to do so may only change in a
// reviewed diff.
//
// It cannot see intent: opening an existing file with O_WRONLY (no O_TRUNC)
// overwrites bytes too. That is why the index writer of stage 1 must use
// O_APPEND|O_CREATE (FR-43) and the compact rewrite must write a temporary file
// and rename it (FR-45), both of which a reviewer checks by reading index.go.

// deletionPatterns are the ways a destructive call could enter the code. They
// are matched against source text, so they cover method forms too (".Remove("
// catches f.Remove, "RemoveAll" catches os.RemoveAll and f.RemoveAll).
var deletionPatterns = []string{
	// Removing a name.
	"os.Remove",
	"RemoveAll",
	".Remove(",
	"syscall.Unlink",
	"syscall.Unlinkat",
	"SYS_UNLINK", // also catches syscall.SYS_UNLINK and raw SYS_UNLINK
	"unlinkat(",
	"unlink(",
	// Replacing or truncating bytes that are already there: a rename without
	// RENAME_NOREPLACE loses the destination, os.Create truncates an existing
	// file, so both are as destructive as unlink.
	"os.Rename",
	"syscall.Rename",
	"syscall.Renameat", // renameat(2) overwrites the destination unless renamedat2 is used
	"SYS_RENAME",       // renameat/rename through syscall.Syscall*
	// "os.Create(" with the parenthesis: os.Create truncates an existing file, while
	// os.CreateTemp cannot (it creates a new file with O_EXCL and a unique name), and
	// the stage that writes the index needs the second one. A pattern without the
	// parenthesis would push that stage into widening the allow-list, which is the
	// thing that makes an allow-list untrustworthy (R5-4).
	"os.Create(",
	"syscall.Creat(", // O_WRONLY|O_CREAT|O_TRUNC by definition, its mode argument is permissions
	"os.WriteFile",
	"Truncate",
	"Ftruncate",
	"SYS_FTRUNCATE", // also catches syscall.SYS_FTRUNCATE: the text patterns are case-sensitive, so "Ftruncate" does not cover the raw spelling (R11-1 note)
	"syscall.Rmdir",
	"O_TRUNC",
}

// deletionAllowed is the whole destructive surface of the product (AC-24, NFR-4): the two
// unlinkat primitives of --purge, and nothing else until 3d adds --fsck --compact. A key names
// one call, not a class of them; nothing joins it without a specification change.
var deletionAllowed = map[string]bool{
	"sys_linux.go:SYS_UNLINK#1": true,
	"sys_linux.go:SYS_UNLINK#2": true,
}

type deletionSite struct {
	file       string
	line       int
	text       string
	sample     string
	occurrence int // 1-based index of this site among identical file+pattern hits
}

// key is the allow-list key of this site: the file, the pattern that matched, and
// which occurrence of that pair inside the file this is. The occurrence number is
// what makes the key name one call rather than a class of them: without it, allowing
// the first os.RemoveAll in purge.go would also excuse every later one, so a new
// destructive site would need no reviewed entry at all (R6-2).
//
// The number is the ordinal in source order, not a line number. Inserting a site
// above an existing one shifts the ordinals, and the entry the stage 3 author wrote
// then stops matching, which fails the test and sends the change back to review. That
// is the intended direction: an exemption that quietly keeps working after the code
// around it changed is the failure mode AC-24 exists to prevent.
func (d deletionSite) key() string {
	if d.occurrence <= 1 {
		return d.file + ":" + d.sample + "#1"
	}
	return fmt.Sprintf("%s:%s#%d", d.file, d.sample, d.occurrence)
}

// notAllowed returns the keys the allow-list does not cover. It takes keys rather
// than a concrete site type because the deletion list and the open-flags list have to
// behave identically, and both directions have to be testable: an entry must clear
// exactly its own site and nothing else (AC-24 asks for a unit test with a table).
func notAllowed(keys []string, allowed map[string]bool) []string {
	var out []string
	for _, k := range keys {
		if !allowed[k] {
			out = append(out, k)
		}
	}
	return out
}

// allowListIsExact reports the failures of an allow-list against the hits it is meant
// to cover: an entry that matches nothing is dead weight that will be copied into the
// next stage and trusted, so it is an error rather than a warning.
func allowListIsExact(keys []string, allowed map[string]bool) []string {
	var problems []string
	covered := map[string]bool{}
	for _, k := range keys {
		covered[k] = true
	}
	for key := range allowed {
		if !covered[key] {
			problems = append(problems, fmt.Sprintf(
				"allow-list entry %q matches no site the guard found; it is either stale or "+
					"written against a pattern that does not occur (AC-24)", key))
		}
	}
	return problems
}

// scanForDeletions reports every deletion-pattern hit in the .go files under dir.
//
// Matching is whitespace-insensitive and comment-aware, because a call written as
//
//	return syscall.
//		Unlink(path)
//
// is valid Go and contains no line that holds the pattern. Comment lines are still
// ignored, so prose in this repository can name os.Remove without tripping the
// guard. Test files are skipped: this file carries the patterns themselves.
func scanForDeletions(dir string) ([]deletionSite, error) {
	var paths []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			// testdata holds recorded rm output, and work/ holds the coreutils
			// reference checkout; neither is our program.
			switch info.Name() {
			case "testdata", "work", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || isTestFile(path) {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)

	var hits []deletionSite
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		// The key names the file by its path inside the program, not by its base name:
		// with the base name alone, allowing src/purge.go:RemoveAll#1 would also excuse
		// src/sub/purge.go:RemoveAll#1 (R7-4).
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil, err
		}
		counts := map[string]int{}
		for _, hit := range matchDeletionPatterns(string(raw)) {
			base := filepath.ToSlash(rel)
			counts[hit.sample]++
			hits = append(hits, deletionSite{
				file:       base,
				line:       hit.line,
				text:       hit.text,
				sample:     hit.sample,
				occurrence: counts[hit.sample],
			})
		}
	}
	return hits, nil
}

// isTestFile reports whether a file is genuinely a test file: the name is not the
// criterion, because any file whose name ends in "_test.go" is compiled into the test
// binary whether or not it contains tests, and its package-level initializers run on
// every go test run. A file with that name that does not import "testing" is therefore
// ordinary program code with a name that hides it from the guards, so it is guarded
// (R5-5). Files that do import testing are the only exception, and it is deliberate:
// tests have to create and delete files, and they are not in the released binary.
func isTestFile(path string) bool {
	if !strings.HasSuffix(path, "_test.go") {
		return false
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		// Unreadable or unparsable: guard it, which is the fail-closed direction.
		return false
	}
	for _, imp := range f.Imports {
		if imp.Path != nil && strings.Trim(imp.Path.Value, "`\"") == "testing" {
			return true
		}
	}
	return false
}

type deletionMatch struct {
	start, end int // byte range of the match in the comment-stripped source
	line       int
	text       string
	sample     string
}

// matchDeletionPatterns finds pattern hits in one file. The text is first reduced to
// code only (comments dropped) and then matched without whitespace, with the line of
// each hit recovered from its byte offset.
//
// Comments are taken from the parser, not from searching for "//": the sequence also
// occurs inside string literals, and blanking from there to the end of the line would
// hide everything written to its right, which is exactly how a destructive call could
// be made invisible (R4-1). A file that does not parse is matched as-is, so a parse
// failure can only ever add hits, never remove them.
func matchDeletionPatterns(src string) []deletionMatch {
	var out []deletionMatch
	// Line start offsets, so an offset in the stripped text maps back to a line.
	lineStarts := []int{0}
	for i, c := range src {
		if c == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	lineOf := func(off int) int {
		lo, hi := 0, len(lineStarts)-1
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if lineStarts[mid] <= off {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		return lo + 1
	}
	lineText := func(line int) string {
		start := lineStarts[line-1]
		end := len(src)
		if line < len(lineStarts) {
			end = lineStarts[line] - 1
		}
		return strings.TrimSpace(src[start:end])
	}

	// Blank out the byte range of every real comment. The layout is preserved so
	// offsets still map to lines, and a newline inside a block comment is kept.
	code := []byte(src)
	f, err := parser.ParseFile(token.NewFileSet(), "match.go", src, parser.ParseComments)
	if err == nil {
		for _, c := range f.Comments {
			for _, ln := range c.List {
				start := fset2offset(src, ln.Pos())
				end := fset2offset(src, ln.End())
				if start < 0 || end > len(code) || start >= end {
					continue
				}
				for i := start; i < end; i++ {
					if code[i] != '\n' {
						code[i] = ' '
					}
				}
			}
		}
	}

	// The scan works on the code with every whitespace byte removed. That is exactly the
	// relation the patterns are matched by — a pattern hits when its characters appear in
	// order with only whitespace between them — so the question "does this pattern occur
	// here?" becomes a substring search in one compact string, and the answer for a whole
	// file costs one pass instead of a window restarted at every byte.
	//
	// The old form of this loop walked the source from every offset and skipped whitespace
	// forward. With comments blanked into runs of spaces, the run it had to walk grew with
	// the file, which made the walk quadratic, and the whole suite spent minutes inside it
	// under -race. Nothing about what counts as a hit changed with the rewrite; the
	// equivalence is what TestMatchCoversEveryOccurrenceInTheTokenView walks over the
	// real sources, and TestMatchFindsEveryPatternInEveryLayout over the shapes a bypass
	// would take.
	compact := make([]byte, 0, len(src))
	at := make([]int, 0, len(src))   // compact index -> offset of that byte
	from := make([]int, 0, len(src)) // compact index -> first offset a match there starts from
	wsStart := -1
	for i := 0; i < len(code); i++ {
		c := code[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if wsStart < 0 {
				wsStart = i
			}
			continue
		}
		start := i
		if wsStart >= 0 {
			start = wsStart
		}
		compact = append(compact, c)
		at = append(at, i)
		from = append(from, start)
		wsStart = -1
	}
	cs := string(compact)

	for _, pat := range deletionPatterns {
		patCompact := strings.ReplaceAll(pat, " ", "")
		if patCompact == "" {
			continue // no pattern is empty; an empty one would match everywhere
		}
		for j := 0; j+len(patCompact) <= len(cs); {
			k := strings.Index(cs[j:], patCompact)
			if k < 0 {
				break
			}
			j += k
			last := j + len(patCompact) - 1
			// The line of the first byte of the match, not of the whitespace in front of
			// it: a call that opens a line belongs to that line, and the report quotes the
			// line it names.
			line := lineOf(at[j])
			out = append(out, deletionMatch{
				start: from[j], end: at[last] + 1,
				line: line, text: lineText(line), sample: pat,
			})
			j = last + 1 // the next hit starts after this one, as the old walk did
		}
	}
	// One hit per *call*, not per line. Deduplicating by line was the obvious thing
	// until someone wrote two destructive calls on one line — which is exactly what a
	// `--purge` helper looks like — and the second one vanished from the report, along
	// with its own allow-list entry (R7-1). Overlapping ranges are the honest test for
	// "the same call": "os.Remove" and ".Remove(" cover the same bytes, while two calls
	// occupy disjoint ones.
	sort.Slice(out, func(i, j int) bool {
		if out[i].start != out[j].start {
			return out[i].start < out[j].start
		}
		return out[i].end > out[j].end // the widest pattern at this start wins
	})
	var unique []deletionMatch
	end := -1
	for _, m := range out {
		if m.start < end {
			continue // contained in a match already kept
		}
		unique = append(unique, m)
		end = m.end
	}
	sort.Slice(unique, func(i, j int) bool {
		if unique[i].line != unique[j].line {
			return unique[i].line < unique[j].line
		}
		return unique[i].start < unique[j].start
	})
	return unique
}

func TestNoDeletionCallsOutsideAllowedFiles(t *testing.T) {
	hits, err := scanForDeletions(".")
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for _, h := range hits {
		if !deletionAllowed[h.key()] {
			t.Errorf("%s:%d: %q matches %q and %s is not allow-listed (FR-30, NFR-4, AC-24)",
				h.file, h.line, h.text, h.sample, h.key())
		}
	}
	// Pinned as a literal in TestDeletionSurfaceIsPinned, the way journalOpenKeys is below.
	// The other allow-list opened at stage 1b with exactly one entry: the append-only
	// journal. What it may contain is written here as a literal rather than as "not
	// empty", so a second destructive open has to change this line too — a reviewed
	// diff, not only a new map entry (AC-24).
	if len(openFlagsAllowed) != len(journalOpenKeys) {
		t.Errorf("the open-flags allow-list = %v, want the %d entry/entries of the journal",
			openFlagsAllowed, len(journalOpenKeys))
	}
	for key := range openFlagsAllowed {
		if !journalOpenKeys[key] {
			t.Errorf("%q is excused by the open-flags allow-list but is not the journal open; "+
				"a new destructive open needs its own reviewed entry here and in docs/allowlist.md", key)
		}
	}
	for key := range journalOpenKeys {
		if !openFlagsAllowed[key] {
			t.Errorf("the journal open %q is no longer allow-listed; the index cannot be written", key)
		}
	}
}

// journalOpenKeys is the whole set of opens stage 1b is allowed to perform with
// destructive flags: the journal of FR-40, appended and never truncated. See the
// comment on openFlagsAllowed for why each bit is there.
var journalOpenKeys = map[string]bool{
	"sys_linux.go:O_APPEND|O_CREAT|O_WRONLY#1": true,
}

// TestScanDetectsDeletions proves the guard is not vacuous: every kind of
// destructive call must be reported, comments must be ignored, and the test-file
// exception must be keyed on importing "testing" rather than on the file name.
func TestScanDetectsDeletions(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("bad.go", `package main

func a() { os.Remove("x") }
func b() { os.RemoveAll("x") }
func c() { os.Create("x") }
func d() { os.Rename("a", "b") }
func e() { os.Truncate("x", 0) }
func f() { h.Remove("x") }
func g() { syscall.Unlink("x") }
func h() { f, _ := os.OpenFile("x", os.O_WRONLY|os.O_TRUNC, 0) }
func i() { syscall.
	Unlink("split over two lines") }
`)
	write("commented.go", "package main\n\n// os.Remove is only mentioned here\nfunc z() {}\n")
	write("ok.go", "package main\n\nfunc ok() { _ = 1 }\n")
	// A file named *_test.go that does not import "testing" is not a test: it is
	// compiled into the test binary anyway and its initializers run on every go test
	// run, so it must not be able to hide a destructive call behind the name (R5-5).
	write("fake_test.go", "package main\n\nvar x = \"os.Remove\"\n")
	// A genuine test file is the one deliberate exception: tests create and delete
	// files, and they are not in the released binary.
	write("real_test.go", "package main\n\nimport \"testing\"\n\nvar x = \"os.Remove\"\n"+
		"func TestX(t *testing.T) {}\n")

	hits, err := scanForDeletions(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	gotLines := map[int]bool{}
	byFile := map[string]int{}
	for _, h := range hits {
		byFile[h.file]++
		if h.file == "fake_test.go" {
			continue // asserted below
		}
		if h.file != "bad.go" {
			t.Errorf("unexpected hit outside bad.go: %+v", h)
			continue
		}
		gotLines[h.line] = true
	}
	if byFile["fake_test.go"] != 1 {
		t.Errorf("a *_test.go file that does not import testing got %d hits, want 1: %v",
			byFile["fake_test.go"], hits)
	}
	if byFile["real_test.go"] != 0 {
		t.Errorf("a genuine test file got %d hits, want 0: %v", byFile["real_test.go"], hits)
	}
	// One hit per destructive site; the comment, the clean file and the test file
	// must contribute nothing. Line 11 is the call written across two lines, which
	// a line-by-line scanner would not see at all (R3-2): the hit is reported at the
	// line where the call starts.
	wantLines := []int{3, 4, 5, 6, 7, 8, 9, 10, 11}
	if byFile["bad.go"] != len(wantLines) {
		t.Fatalf("hits = %d (%v), want %d", len(hits), hits, len(wantLines))
	}
	for _, l := range wantLines {
		if !gotLines[l] {
			t.Errorf("line %d of bad.go was not reported (hits: %v)", l, hits)
		}
	}
}

// fset2offset converts a token.Pos from a FileSet that has no files in it (the
// parser's own) into an index into src. Positions from a single-file parse are
// 1-based and contiguous, so the mapping is a subtraction.
func fset2offset(src string, pos token.Pos) int {
	off := int(pos) - 1
	if off < 0 || off > len(src) {
		return -1
	}
	return off
}
