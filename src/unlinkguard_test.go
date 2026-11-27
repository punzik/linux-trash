package main

import (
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
	"SYS_RENAME", // renameat/rename through syscall.Syscall*
	"os.Create",
	"os.WriteFile",
	"Truncate",
	"Ftruncate",
	"syscall.Rmdir",
	"O_TRUNC",
}

// deletionAllowed lists the exact "file:pattern" pairs that may appear. Stage 3
// adds e.g. "purge.go:RemoveAll" (FR-55) and "index.go:os.Rename" for the
// compact rewrite (FR-45). Nothing may join the list without a specification
// change, and the list must stay empty until then.
var deletionAllowed = map[string]bool{}

type deletionSite struct {
	file   string
	line   int
	text   string
	sample string
}

// key is the allow-list key of this site.
func (d deletionSite) key() string { return d.file + ":" + d.sample }

// scanForDeletions reports every deletion-pattern hit in the .go files of dir,
// ignoring comment lines and test files (this file carries the patterns).
func scanForDeletions(dir string) ([]deletionSite, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)

	var hits []deletionSite
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, pat := range deletionPatterns {
				if strings.Contains(line, pat) {
					hits = append(hits, deletionSite{
						file:   filepath.Base(p),
						line:   i + 1,
						text:   strings.TrimSpace(line),
						sample: pat,
					})
					break
				}
			}
		}
	}
	return hits, nil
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
	if len(deletionAllowed) != 0 {
		t.Errorf("the allow-list must be empty until stage 3 adds --purge/--fsck, got %v", deletionAllowed)
	}
}

// TestScanDetectsDeletions proves the guard is not vacuous: every kind of
// destructive call must be reported, comments and test files must be ignored.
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
`)
	write("commented.go", "package main\n\n// os.Remove is only mentioned here\nfunc z() {}\n")
	write("ok.go", "package main\n\nfunc ok() { _ = 1 }\n")
	write("guard_test.go", "package main\n\nvar x = \"os.Remove\"\n")

	hits, err := scanForDeletions(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	gotLines := map[int]bool{}
	for _, h := range hits {
		if h.file != "bad.go" {
			t.Errorf("unexpected hit outside bad.go: %+v", h)
			continue
		}
		gotLines[h.line] = true
	}
	// One hit per destructive line; the comment, the clean file and the test
	// file must contribute nothing.
	wantLines := []int{3, 4, 5, 6, 7, 8, 9, 10}
	if len(hits) != len(wantLines) {
		t.Fatalf("hits = %d (%v), want %d", len(hits), hits, len(wantLines))
	}
	for _, l := range wantLines {
		if !gotLines[l] {
			t.Errorf("line %d of bad.go was not reported (hits: %v)", l, hits)
		}
	}
}

// TestDeletionPatternsCoverDestructiveCalls pins the pattern set itself, so that
// removing a pattern cannot silently weaken the guard.
func TestDeletionPatternsCoverDestructiveCalls(t *testing.T) {
	mustMatch := []string{
		`os.Remove("x")`,
		`os.RemoveAll("x")`,
		`dir.Remove("x")`,
		`dir.RemoveAll("x")`,
		`syscall.Unlink("x")`,
		`syscall.Unlinkat(fd, "x", 0)`,
		`unlinkat(fd, "x", 0)`,
		`os.Rename("a", "b")`,
		`syscall.Rename("a", "b")`,
		`os.Create("x")`,
		`os.Truncate("x", 0)`,
		`os.OpenFile("x", os.O_WRONLY|os.O_TRUNC, 0o600)`,
		`os.WriteFile("x", b, 0o600)`,
		`syscall.Ftruncate(fd, 0)`,
		`syscall.Rmdir("x")`,
		`syscall.Syscall6(syscall.SYS_RENAMEAT2, ...)`,
		`syscall.Syscall(syscall.SYS_UNLINK, uintptr(unsafe.Pointer(p)), 0, 0)`,
		`syscall.Syscall(SYS_UNLINK, uintptr(unsafe.Pointer(p)), 0, 0)`,
		`f.Truncate(0)`,
	}
	for _, line := range mustMatch {
		matched := false
		for _, pat := range deletionPatterns {
			if strings.Contains(line, pat) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("no deletionPattern matches %q; the guard would miss it", line)
		}
	}
}
