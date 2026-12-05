package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The --to destination of --restore (FR-53, D3-15): the object goes to the directory the user
// named rather than to the one the journal recorded. These cases are apart from the round trip
// in restore_test.go because the promise they hold is about a destination the *command line*
// chose — it must exist, it must not be the basket, and the program must not build it.

// TestAC20RestoreToAnotherDirectory is AC-20's last clause: --to puts the object in the named
// directory under the name the journal recorded.
func TestAC20RestoreToAnotherDirectory(t *testing.T) {
	s := newListScratch(t)
	deep := filepath.Join(s.x, "deep")
	if err := os.Mkdir(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(deep, "report.md")
	mtime := time.Date(2020, 6, 7, 8, 9, 10, 0, time.UTC)
	writeFileNamed(t, src, 0o604, mtime)
	before := stampPath(t, src)
	moveTo(t, deep, "report.md")
	dest := filepath.Join(s.root, "elsewhere")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}

	// The listing first, for two reasons: it is how the id is found, and runFrom leaves the
	// process where it sent the program, so this is also what moves the process out of the
	// directory the test is about to remove.
	parkAt(t, s.root)
	id := listIDFor(t, s.root, "report.md")
	// The original directory goes away entirely: --to answers "put it here instead", and a
	// restore that still needed the recorded parent to exist could not.
	if err := os.Remove(deep); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.root, "--restore", "--to="+dest, id)
	if code != exitOK {
		t.Fatalf("--restore --to exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	landed := stampPath(t, filepath.Join(dest, "report.md"))
	if landed != before {
		t.Errorf("the object at %s is %+v, want %+v", dest, landed, before)
	}
	// The record keeps the source it recorded (§3b), so where the object was put is a fact
	// about this run rather than a rewrite of the object's history.
	if got := lastRecord(t, s.uidDir, id); string(got.Src) != src {
		t.Errorf("the restored record says src %q, want the trashed path %q", string(got.Src), src)
	}
}

// TestRestoreToDoesNotCreateDirectories is D3-15: the mode restores an object, not a
// directory tree. Creating the parent would invent a location the user did not ask for and
// would then own the permissions of.
func TestRestoreToDoesNotCreateDirectories(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "one.txt")
	writeFile(t, src)
	moveTo(t, s.x, "one.txt")

	id := listIDFor(t, s.x, "one.txt")
	missing := filepath.Join(s.root, "not", "made")
	code, _, errOut := runFrom(t, s.x, "--restore", "--to="+missing, id)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "cannot restore '"+id+"'") || !strings.Contains(errOut, missing) {
		t.Errorf("stderr = %q, want the id and the directory that is not there", errOut)
	}
	if _, err := lstatPath(filepath.Join(s.root, "not")); err == nil {
		t.Error("--to created the directory it was told was missing")
	}
	if names := objectNames(t, s.uidDir); len(names) != 1 {
		t.Errorf("the basket holds %v, want the object still in it", names)
	}
}

// TestRestoreToRefusesTheBasketIsD315: an object restored into the basket becomes an object
// no record accounts for, which is the discrepancy FR-51 promises to report and the next
// --purge would offer for deletion.
func TestRestoreToRefusesTheBasket(t *testing.T) {
	for _, dest := range []string{"basket", "trash"} {
		t.Run(dest, func(t *testing.T) {
			s := newListScratch(t)
			src := filepath.Join(s.x, "one.txt")
			writeFile(t, src)
			moveTo(t, s.x, "one.txt")
			id := listIDFor(t, s.x, "one.txt")

			target := s.uidDir
			if dest == "trash" {
				target = filepath.Join(s.root, trashDirName)
			}
			code, _, errOut := runFrom(t, s.x, "--restore", "--to="+target, id)
			if code != exitFailure {
				t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
			}
			if !strings.Contains(errOut, "is inside the trash directory") {
				t.Errorf("stderr = %q, want the refusal that names the basket", errOut)
			}
			if names := objectNames(t, s.uidDir); len(names) != 1 {
				t.Errorf("the basket holds %v, want the object untouched", names)
			}
		})
	}
}
