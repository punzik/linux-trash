package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Tests of the two allow-lists AC-24 needs: the list of places that may delete a
// file, and the list of opens that may carry a destructive access mode. Both are
// empty at this stage, so everything that makes them work has to be tested against
// synthetic entries, or the mechanism could be inverted and nothing would notice
// (R5-2, R5-3). The document describing them is checked here too, because a list
// whose format lives only in code is a list a reviewer cannot verify.

// TestDeletionAllowListIsExact covers the direction of the allow-list that the rest
// of the suite cannot see: an entry has to suppress its own site and only its own
// site. The list itself is empty until stage 3, so without this table the whole
// mechanism could be inverted or misspelled and every test would stay green (R5-2).
func TestDeletionAllowListIsExact(t *testing.T) {
	hits := []string{
		"purge.go:os.Remove#1",
		"purge.go:syscall.Unlink#1",
		"index.go:.Remove(#1",
	}
	for _, tc := range []struct {
		name     string
		allowed  map[string]bool
		wantLeft []string // keys that must still be reported
	}{
		{
			name:     "empty list reports everything",
			allowed:  nil,
			wantLeft: hits,
		},
		{
			name:     "one entry clears exactly its own site",
			allowed:  map[string]bool{"index.go:.Remove(#1": true},
			wantLeft: []string{"purge.go:os.Remove#1", "purge.go:syscall.Unlink#1"},
		},
		{
			name:     "a file name alone does not clear the file",
			allowed:  map[string]bool{"purge.go:os.Remove#1": true},
			wantLeft: []string{"purge.go:syscall.Unlink#1", "index.go:.Remove(#1"},
		},
		{
			name:     "a pattern from another file does not leak",
			allowed:  map[string]bool{"index.go:syscall.Unlink#1": true},
			wantLeft: hits,
		},
	} {
		left := notAllowed(hits, tc.allowed)
		if len(left) != len(tc.wantLeft) {
			t.Errorf("%s: %d sites left, want %d (%v)", tc.name, len(left), len(tc.wantLeft), left)
			continue
		}
		for i, want := range tc.wantLeft {
			if left[i] != want {
				t.Errorf("%s: site %d is %q, want %q", tc.name, i, left[i], want)
			}
		}
	}
}

func TestDeletionAllowListHasNoStaleEntries(t *testing.T) {
	hits := []string{"purge.go:os.Remove#1", "purge.go:os.Remove#2"}
	problems := allowListIsExact(hits, map[string]bool{
		"purge.go:os.Remove#1": true, // matches
		"index.go:.Remove(#1":  true, // matches nothing
		"purge.go:RemoveAll":   true, // the pattern, but no occurrence: not a site
	})
	if len(problems) != 2 {
		t.Fatalf("stale entries reported = %d (%v), want 2", len(problems), problems)
	}
	for _, p := range problems {
		if !strings.Contains(p, "matches no site") {
			t.Errorf("stale-entry message does not say what is wrong: %q", p)
		}
	}
	if got := allowListIsExact(hits, map[string]bool{
		"purge.go:os.Remove#1": true, "purge.go:os.Remove#2": true,
	}); len(got) != 0 {
		t.Errorf("an exact allow-list reported %v, want nothing", got)
	}
}

// unexcusedDeletionHits reports the deletion-pattern hits of dir that deletionAllowed does
// not excuse. It is the textual half of the negative control in
// TestGuardAcceptsLegitimateOpens: "no hits at all" stopped being the right question when
// 3c put the two unlinkat primitives of --purge on the list, and what the control has to
// prove is that nothing *else* is destructive (AC-24, D3-5).
func unexcusedDeletionHits(t *testing.T, dir string) []string {
	t.Helper()
	hits, err := scanForDeletions(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return notAllowed(deletionKeys(hits), deletionAllowed)
}

// TestDeletionSurfaceIsPinned is the stage-3 half of the discipline journalOpenKeys has:
// the destructive surface of the product is written out as a literal here, so a third site
// has to change this line too. An allow-list that only ever grows is a list nobody reads,
// and the stage that adds --fsck --compact has to say what it added rather than inherit an
// exemption (AC-24, NFR-4, D3-5). Staleness is a different check and lives elsewhere:
// TestRenameIsAlwaysNoreplace runs allowListIsExact over the sites the guard really finds.
func TestDeletionSurfaceIsPinned(t *testing.T) {
	want := map[string]bool{
		"sys_linux.go:SYS_UNLINK#1": true, // unlinkNameFD: flags 0, removes a name (FR-55)
		"sys_linux.go:SYS_UNLINK#2": true, // removeEmptyDirFD: AT_REMOVEDIR, an empty directory (D3-27)
	}
	if len(deletionAllowed) != len(want) {
		t.Fatalf("the destructive surface is %v, want %v", deletionAllowed, want)
	}
	for key := range want {
		if !deletionAllowed[key] {
			t.Errorf("%q is no longer allow-listed; the program cannot remove what --purge was "+
				"asked to remove", key)
		}
	}
	for key := range deletionAllowed {
		if !want[key] {
			t.Errorf("%q is allow-listed but is not part of the pinned surface; a new destructive "+
				"site has to change this test too, so that it is a reviewed diff in two places", key)
		}
	}
}

// TestDeletionKeysSeparateIdenticalSites is the R6-2 regression: two calls of the same
// kind in one file must not share an allow-list key, or allowing the first silently
// allows the second.
func TestDeletionKeysSeparateIdenticalSites(t *testing.T) {
	dir := t.TempDir()
	body := "package main\n\n" +
		"import \"os\"\n\n" +
		"func a() { os.RemoveAll(\"x\") }\n" +
		"func b() { os.RemoveAll(\"y\") }\n" +
		"func c() { os.RemoveAll(\"z\") }\n"
	if err := os.WriteFile(filepath.Join(dir, "purge.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	hits, err := scanForDeletions(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d (%v), want 3", len(hits), hits)
	}
	seen := map[string]bool{}
	for _, h := range hits {
		if seen[h.key()] {
			t.Errorf("two distinct calls share the key %q: %v", h.key(), hits)
		}
		seen[h.key()] = true
	}
	// Excusing one of them must leave the other two reported.
	one := hits[0].key()
	left := notAllowed(deletionKeys(hits), map[string]bool{one: true})
	if len(left) != 2 {
		t.Errorf("after allowing %q, %d sites are left, want 2 (%v)", one, len(left), left)
	}
	if problems := allowListIsExact(deletionKeys(hits), map[string]bool{one: true}); len(problems) != 0 {
		t.Errorf("a live entry reported as stale: %v", problems)
	}
}

func deletionKeys(hits []deletionSite) []string {
	keys := make([]string, 0, len(hits))
	for _, h := range hits {
		keys = append(keys, h.key())
	}
	return keys
}

// TestDeletionKeysSeparateCallsOnOneLine is the R7-1 regression: the shape of a
// --purge helper is precisely "os.RemoveAll(dir); return syscall.Unlink(tmp)" — two
// destructive calls on one line. Deduplicating by line reported one of them, so the
// second inherited the allow-list entry written for the first.
func TestDeletionKeysSeparateCallsOnOneLine(t *testing.T) {
	dir := t.TempDir()
	body := "package main\n\n" +
		"import (\n\t\"os\"\n\t\"syscall\"\n)\n\n" +
		"func a(p string) error { os.RemoveAll(p); return syscall.Unlink(p + \".tmp\") }\n" +
		"func b(p string) error { return os.Remove(p) }\n"
	if err := os.WriteFile(filepath.Join(dir, "purge.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	hits, err := scanForDeletions(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	keys := deletionKeys(hits)
	// The first line must contribute two sites, not one.
	if len(keys) != 3 {
		t.Fatalf("keys = %v, want three sites (RemoveAll, Unlink on line 5; Remove on line 6)", keys)
	}
	seen := map[string]bool{}
	for _, k := range keys {
		if seen[k] {
			t.Errorf("two distinct calls share the key %q (%v)", k, keys)
		}
		seen[k] = true
	}
	// Excusing one of them must leave the other two reported. The sample that names
	// the site is whichever pattern matched first at that offset ("os.Remove" matches
	// inside "os.RemoveAll"), which is why the assertion is about counts and identity
	// rather than about a particular pattern name.
	first := keys[0]
	left := notAllowed(keys, map[string]bool{first: true})
	if len(left) != 2 {
		t.Errorf("allowing %q left %d sites (%v), want 2", first, len(left), left)
	}
	for _, k := range left {
		if k == first {
			t.Errorf("the excused site is still reported: %q", k)
		}
	}
	if !strings.Contains(keys[1], "syscall.Unlink") {
		t.Errorf("the unlink on the shared line is not its own site: %v", keys)
	}
}

// TestOpenFlagsKeysSeparateCalls is the R7-3 regression: the second allow-list had
// file-plus-mode keys for two rounds after the first one was called out for exactly
// that, and one entry excused every destructive open of a file.
func TestOpenFlagsKeysSeparateCalls(t *testing.T) {
	dir := t.TempDir()
	body := "package main\n\n" +
		"import (\n\t\"os\"\n\t\"syscall\"\n)\n\n" +
		"const destructive = syscall.O_WRONLY | syscall.O_TRUNC\n\n" +
		"func first(p string) { f, _ := os.OpenFile(p, destructive, 0o600); _ = f }\n" +
		"func second(p string) { f, _ := os.OpenFile(p, destructive, 0o600); _ = f }\n"
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture is a file of its own. Overwriting a program file with it used to
	// work, and stopped working the moment another file began to depend on the
	// declarations of the file being replaced: the type check then failed for reasons
	// that have nothing to do with what is being measured.
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// The two calls must produce two different keys. Excusing one of them has to leave
	// the other reported: with a file+mode key both disappeared together, which is how
	// an allow-list stops meaning anything.
	firstRun := syscallDisciplineViolations(t, dir)
	keys := openFlagKeysOf(firstRun)
	if len(keys) != 2 {
		t.Fatalf("destructive opens reported = %d (%v), want 2 distinct sites", len(keys), keys)
	}
	if keys[0] == keys[1] {
		t.Fatalf("two distinct destructive opens share the key %q", keys[0])
	}
	if !strings.HasSuffix(keys[0], "#1") || !strings.HasSuffix(keys[1], "#2") {
		t.Errorf("open-flags keys = %v, want them numbered within the file", keys)
	}
}

// TestDeletionKeysAreScopedToTheirDirectory is the R7-4 regression: the key used the
// base name, so a file in a subdirectory reused the exemption written for the file of
// the same name upstairs.
func TestDeletionKeysAreScopedToTheirDirectory(t *testing.T) {
	dir := t.TempDir()
	body := "package main\n\nimport \"os\"\n\nfunc a() { os.RemoveAll(\"x\") }\n"
	for _, name := range []string{"purge.go", filepath.Join("sub", "purge.go")} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := scanForDeletions(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	keys := deletionKeys(hits)
	if len(keys) != 2 {
		t.Fatalf("keys = %v, want one per file", keys)
	}
	if keys[0] == keys[1] {
		t.Fatalf("two files in different directories share the key %q", keys[0])
	}
	if keys[0] != "purge.go:os.Remove#1" || keys[1] != "sub/purge.go:os.Remove#1" {
		t.Errorf("keys = %v, want the path inside the program, so a reviewer sees which file is excused",
			keys)
	}
}

// TestOpenFlagsKeyIgnoresReadOnlyOpens is the R8-4 regression: the occurrence number
// counted every open in the file, so the key the document shows for the first
// destructive open was dead as soon as anything read a file above it.
func TestOpenFlagsKeyIgnoresReadOnlyOpens(t *testing.T) {
	dir := t.TempDir()
	body := "package main\n\n" +
		"import (\n\t\"os\"\n\t\"syscall\"\n)\n\n" +
		"const destructive = syscall.O_WRONLY | syscall.O_TRUNC\n\n" +
		"func readOnlyFirst(p string) { f, _ := os.OpenFile(p, os.O_RDONLY, 0); _ = f }\n" +
		"func anotherReadOnly(p string) (*os.File, error) { return os.Open(p) }\n" +
		"func destructiveFirst(p string) { f, _ := os.OpenFile(p, destructive, 0o600); _ = f }\n"
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture is a file of its own. Overwriting a program file with it used to
	// work, and stopped working the moment another file began to depend on the
	// declarations of the file being replaced: the type check then failed for reasons
	// that have nothing to do with what is being measured.
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := openFlagKeysOf(syscallDisciplineViolations(t, dir))
	if len(keys) != 1 {
		t.Fatalf("keys = %v, want one destructive open", keys)
	}
	if !strings.HasSuffix(keys[0], "#1") {
		t.Errorf("the first destructive open in a file with two read-only opens above it is keyed %q, want …#1",
			keys[0])
	}
}

// TestFilesStayWithinTheNFR9Limit enforces the size rule that until now lived only in
// prose: NFR-9 allows 500 lines per file, and the only thing that caught a file
// crossing it was a reviewer noticing (R8-5). A file at 600 lines leaves the whole suite
// green, which means the rule is not a rule.
func TestFilesStayWithinTheNFR9Limit(t *testing.T) {
	const limit = 500
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		raw, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Count(string(raw), "\n")
		if !strings.HasSuffix(string(raw), "\n") {
			lines++
		}
		if lines > limit {
			t.Errorf("%s is %d lines, over the NFR-9 limit of %d: split it the way "+
				"syscalldisciplinerules_test.go and openflagstable_test.go were split",
				e.Name(), lines, limit)
		}
	}
}

// openFlagKeysOf extracts the allow-list keys from the violations that mention them.
func openFlagKeysOf(violations []string) []string {
	var out []string
	for _, v := range violations {
		if !strings.Contains(v, "open flags evaluate to") {
			continue
		}
		// "…; only index.go:O_WRONLY|O_TRUNC#1 in the allow-list …"
		i := strings.Index(v, "only ")
		if i < 0 {
			continue
		}
		rest := v[i+len("only "):]
		j := strings.Index(rest, " in the allow-list")
		if j < 0 {
			continue
		}
		out = append(out, rest[:j])
	}
	return out
}

// TestAllowlistDocMatchesTheScanner is the reconciliation docs/allowlist.md rule 5
// promises for stage 4: the document and the guard tables must name the same keys.
// Every key-shaped token the document records has to be a key the guard allow-lists —
// the format examples of the «Формат ключа» section excepted, pinned below so that a
// new hypothetical key in the document is a change this test sees — and every key the
// guard allow-lists has to be named in the document. A record without code is stale
// (allowListIsExact says so); code without a record is what this test says so about,
// in the direction the document lives.
func TestAllowlistDocMatchesTheScanner(t *testing.T) {
	doc, err := os.ReadFile("../docs/allowlist.md")
	if err != nil {
		t.Fatalf("read the allow-list document: %v", err)
	}
	// The format examples are illustrations, not records: purge.go holds no such call
	// (the destructive sites live in sys_linux.go), and the section shows the key shape
	// with them. Pinning them keeps a document edit that invents a key visible here;
	// an example dropping out of the document is not an error — the examples illustrate.
	docExamples := map[string]bool{
		"purge.go:os.Remove#1":      true,
		"purge.go:os.Remove#2":      true,
		"purge.go:syscall.Unlink#1": true,
	}
	allowed := map[string]bool{}
	for key := range deletionAllowed {
		allowed[key] = true
	}
	for key := range openFlagsAllowed {
		allowed[key] = true
	}

	tokens := regexp.MustCompile(`[A-Za-z0-9_]+\.go:[A-Za-z0-9_.|]+#[0-9]+`).
		FindAllString(string(doc), -1)
	seen := map[string]bool{}
	for _, token := range tokens {
		seen[token] = true
		if !allowed[token] && !docExamples[token] {
			t.Errorf("the document records %q, but the guard allows no such site and it is not a pinned format example", token)
		}
	}
	for key := range allowed {
		if !seen[key] {
			t.Errorf("the guard allow-lists %q, but the document does not name it: the record goes into the document in the same diff as the code", key)
		}
	}
}
