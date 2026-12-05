package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The basket as a destination: what `--restore` does when the place a record points at is
// inside a trash directory. The rule is D3-15, arrived at from both directions — the `--to`
// half lives in restoreto_test.go, and these are the half where the destination came out of
// the journal instead of the command line. A rule that only guards the path the user typed
// guards one of the two ways a destination is made.

// TestRestoreRefusesARecordWhoseSourceIsInTheBasket is D3-15 arrived at from the other side.
// The check that a destination is not the basket used to sit on the --to path only, which left
// the second way a destination is made — the `src` of a record — unchecked. Both are the same
// mistake: the object would be put into a directory --list scans for objects no record accounts
// for, so --restore would have created the discrepancy FR-51 promises to report, and the object
// would then be offered to --purge as something the journal no longer describes.
//
// The program cannot write such a record itself (FR-24 refuses to move an object that is already
// in a basket), so this is a journal that was edited or moved. It is still refused, because a
// record is trusted only while it is true about the basket, and one that points into the basket
// is not.
func TestRestoreRefusesARecordWhoseSourceIsInTheBasket(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "in-basket", stateTrashed, filepath.Join(s.uidDir, "landed.txt"), false)

	code, out, errOut := runFrom(t, s.x, "--restore", "in-basket")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if want := "is inside the trash directory"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}

	// The object was not moved: the basket holds the object under the name the journal knows
	// and nothing else. A landing inside the basket would have shown up as a second name, and
	// FR-53's free-name suffix would have made it look like a successful restore.
	names := basketDirNames(t, s.uidDir)
	if len(names) != 2 || !names["in-basket"] || !names[indexName] {
		t.Errorf("the basket holds %v, want the object and the journal only", names)
	}
	for _, rec := range journalRecords(t, s.uidDir) {
		if rec.State == stateRestored {
			t.Errorf("the journal was told the record was restored: %s", rec.ID)
		}
	}
}

// TestRestoreRefusesARecordWhoseSourceIsInAnotherBasket covers the half that a comparison
// against this run's basket could not reach: a `src' inside a basket of a *different*
// filesystem. The rule is the one FR-24 holds an operand to — a component named like the trash
// directory, in the resolved path — so a second basket elsewhere is refused as the basket it
// is rather than treated as an ordinary directory.
func TestRestoreRefusesARecordWhoseSourceIsInAnotherBasket(t *testing.T) {
	s := newListScratch(t)
	elsewhere := filepath.Join(s.root, "elsewhere")
	foreign := filepath.Join(elsewhere, trashDirName, "1000")
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	damagedRecord(t, s, "foreign", stateTrashed, filepath.Join(foreign, "landed.txt"), false)

	code, _, errOut := runFrom(t, s.x, "--restore", "foreign")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if want := "is inside the trash directory"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if names := basketDirNames(t, s.uidDir); len(names) != 2 {
		t.Errorf("the basket holds %v, want the object and the journal only", names)
	}
	if entries, err := os.ReadDir(foreign); err == nil && len(entries) != 0 {
		t.Errorf("the foreign basket was written into: %v", entries)
	}
}

// basketDirNames lists the names in the basket directory as a set, the journal included: the
// tests below ask both whether an object appeared where it should not have and whether the
// journal is still the only file that is always there.
func basketDirNames(t *testing.T, uidDir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(uidDir)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	return names
}
