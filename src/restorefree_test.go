package main

import (
	"os"
	"path/filepath"
	"testing"
)

// FR-53 promises `<basename>.restored-<N>`, and the suffix counts from 1. Counting is only a
// promise if the second step is pinned: the loop that finds a free name can start at 1,
// produce `.restored-1`, and still be wrong about the object that finds *that* name taken —
// it would have to derive the next candidate from the recorded name rather than from the
// candidate that just failed, or a third restore would stack `.restored-1.restored-1`.
//
// The occupied pair here is built by hand rather than by two restores, because two restores
// cannot produce it: the second one would have to run before the first wrote its record.
func TestRestoreUnderTwoOccupiedNamesTakesTheSecondSuffix(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	// What stands in the way: the original name, and the first free name next to it.
	writeFile(t, filepath.Join(s.x, "one.txt"))
	first := filepath.Join(s.x, "one.txt.restored-1")
	writeFile(t, first)
	before, err := os.Lstat(first)
	if err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.x, "-f", "--restore="+id)
	if code != exitOK {
		t.Fatalf("--restore -f exit = %d, stdout %q, stderr %q", code, out, errOut)
	}

	second := filepath.Join(s.x, "one.txt.restored-2")
	body, err := os.ReadFile(second)
	if err != nil {
		t.Fatalf("the object did not land as %s: %v", second, err)
	}
	if string(body) != "x" {
		t.Errorf("the restored body is %q, want the object's bytes", body)
	}
	// Both obstacles are untouched, including the one whose name was the next candidate.
	after, err := os.Lstat(first)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Errorf("%s changed: %v (%o), was %v (%o)", first, after, after.Mode(), before, before.Mode())
	}
	for _, name := range []string{"one.txt", "one.txt.restored-1", "one.txt.restored-2"} {
		if _, err := lstatPath(filepath.Join(s.x, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if names := objectNames(t, s.uidDir); len(names) != 0 {
		t.Errorf("the basket still holds %v", names)
	}
	restored := 0
	for _, rec := range journalRecords(t, s.uidDir) {
		if rec.State == stateRestored {
			restored++
		}
	}
	if restored != 1 {
		t.Errorf("%d restored records, want exactly 1", restored)
	}
}
