package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The states of the journal as the listing reports them (FR-41, FR-51, L-11): what a record
// says and what the basket shows are two facts, and the listing owes both. The cases are
// apart from the damaged-basket file because there the directory and the journal disagree,
// while here they agree and the question is which word the listing prints and which filter
// selects it.
// TestListReportsAnErrorRecordTheWayTheJournalLeftIt is the row of the table that L-11 was
// written for, and until now nothing in the tree had an `error` record in it at all — the
// state exists in FR-41, the listing has three rules about it, and no fixture could tell
// whether any of them ran. A record whose object is not in the basket is `missing` unless
// the record itself says the move failed: a failed move left the file where it was, and
// telling the user it is gone is a lie about the one thing they are checking.
func TestListReportsAnErrorRecordTheWayTheJournalLeftIt(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	failedID := "261203190000-failed.txt"
	appendJournalRecord(t, s.uidDir, failedID, stateError, filepath.Join(s.x, "failed.txt"),
		"No space left on device")

	code, out, errOut := runFrom(t, s.x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
	}
	line := lineWith(out, failedID)
	if line == "" {
		t.Fatalf("the error record is not in the listing:\n%s", out)
	}
	if strings.Contains(line, "["+stateMissing+"]") {
		t.Errorf("a failed move was reported as a lost object; FR-41 says the file stayed where it was:\n%s", line)
	}
	// There is no column for the state: FR-50 fixes the five, and the mark of FR-51 is the
	// only thing this table appends. So the way a user finds such a row is the filter, and
	// the way a program finds it is --json; the two assertions below are the contract, and
	// the row above only says the object did not get a mark it must not have.

	// `--state=error` has to select it. An accepted value that selects nothing is the
	// failure mode of every filter in this command, and the state is the one a user types
	// when they want to know what went wrong.
	code, filtered, errOut := runFrom(t, s.x, "--list", "--all", "--state="+stateError)
	if code != exitOK {
		t.Fatalf("--list --state=error exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(filtered, failedID) {
		t.Errorf("--state=error selected nothing, although the journal holds an error record:\n%s", filtered)
	}
	if strings.Contains(filtered, "one.txt") {
		t.Errorf("--state=error also selected a record that is not an error:\n%s", filtered)
	}

	// And the other filter must leave it alone: `--state=trashed` asks for objects the
	// journal believes are in the basket, and a record that says the move failed is not one
	// of them. This is the pair L-11 is about — the state is not overwritten by the mark,
	// so the two filters stay honest.
	code, trashedOnly, errOut := runFrom(t, s.x, "--list", "--all", "--state=trashed")
	if code != exitOK {
		t.Fatalf("--list --state=trashed exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(trashedOnly, "one.txt") {
		t.Errorf("--state=trashed lost the ordinary record:\n%s", trashedOnly)
	}
	if strings.Contains(trashedOnly, failedID) {
		t.Errorf("--state=trashed selected a record that says the move failed:\n%s", trashedOnly)
	}

	// And the reason the journal recorded reaches the machine-readable listing: `err` is a
	// field of the record, `--json` promises the record as it is, and this is the one state
	// where the listing would otherwise lose the sentence the user needs.
	code, jsonOut, errOut := runFrom(t, s.x, "--list", "--all", "--json")
	if code != exitOK {
		t.Fatalf("--list --all --json exit = %d, stderr %q", code, errOut)
	}
	var shown map[string]any
	found := false
	for _, l := range strings.Split(strings.TrimSuffix(jsonOut, "\n"), "\n") {
		if !strings.Contains(l, failedID) {
			continue
		}
		found = true
		if err := json.Unmarshal([]byte(l), &shown); err != nil {
			t.Fatalf("the error line is not JSON (%v):\n%s", err, l)
		}
	}
	if !found {
		t.Fatalf("no JSON line for the error record:\n%s", jsonOut)
	}
	if shown["state"] != stateError {
		t.Errorf("the JSON line says state %v, the journal says %s", shown["state"], stateError)
	}
	if shown["missing"] == true {
		t.Errorf("the JSON line marks an error record missing: %v", shown)
	}
	if reason, _ := shown["err"].(string); reason == "" {
		t.Errorf("the JSON line lost the reason the journal recorded: %v", shown)
	}
}

// TestStagedRecordSurvivesTheMissingMark is the human side of the same rule, and the case
// The rule at hand: the user who sees this line is looking at an interrupted operation, and the
// word that tells them to run `--fsck` must not have been overwritten by the word that
// only says the file is not in the basket.
func TestStagedRecordSurvivesTheMissingMark(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "cut.txt"))
	moveTo(t, s.x, "cut.txt")
	id := listIDFor(t, s.x, "cut.txt")
	if err := os.Remove(filepath.Join(s.uidDir, id)); err != nil {
		t.Fatalf("remove the basket object: %v", err)
	}
	appendJournalRecord(t, s.uidDir, id, stateStaged, filepath.Join(s.x, "cut.txt"))

	code, out, errOut := runFrom(t, s.x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list exit = %d, stderr %q", code, errOut)
	}
	line := lineWith(out, id)
	if !strings.Contains(line, "  ["+stateMissing+"]") {
		t.Errorf("the record without an object is not marked [%s]: %q", stateMissing, line)
	}

	// Both filters find it: the scope by which the user narrows by state is theirs to
	// choose, and the two facts are independent.
	_, byState, _ := runFrom(t, s.x, "--list", "--all", "--state="+stateStaged)
	if !strings.Contains(byState, id) {
		t.Errorf("--state=%s does not find the interrupted record:\n%s", stateStaged, byState)
	}
	_, byMark, _ := runFrom(t, s.x, "--list", "--all", "--state="+stateMissing)
	if !strings.Contains(byMark, id) {
		t.Errorf("--state=%s does not find the record whose object is gone:\n%s", stateMissing, byMark)
	}
}

// TestListSkipsSettledRecords is the definition of `orphan` this file documents: a record
// in a settled state does not account for an object, so an object still in the basket
// after its record says `restored` is an object nothing describes.
func TestListSkipsSettledRecords(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	// The settled record is appended with the program's own writer, so the line has the
	// shape the writer produces and this stays a test of the reader.
	appendJournalRecord(t, s.uidDir, id, stateRestored, "/nowhere")

	_, out, _ := runFrom(t, s.x, "--list", "--all")
	line := lineWith(out, id)
	if line == "" {
		t.Fatalf("the object vanished from the listing once its record said %s:\n%s", stateRestored, out)
	}
	if !strings.Contains(line, "  ["+markOrphan+"]") {
		t.Errorf("an object whose record says %s is not marked [%s]:\n%s", stateRestored, markOrphan, out)
	}
}

// TestListSurvivesARelativeSourcePath is the guard of L-13 applied to the second reader of
// damaged data. FR-41 writes absolute paths, but a journal is a file: it comes back from a
// backup, gets edited, or is copied from a machine that spelled its paths differently. A
// record whose source has no directory part used to be cut as src[:-1], which is a panic
// inside the one command that exists to tell the user the basket is damaged — the message
// they got instead was a Go stack and exit 2.
//
// What the guard then answers is a decision, not only a crash fix: a source path with no
// directory part cannot be compared with the working directory, so such an object leaves
// the default scope and stays reachable through --all. That is the same treatment L-2 gives
// an object with no source at all, for the same reason — the scope is a statement about
// recorded sources, and the listing has no right to invent one. Reporting this class of
// damage as damage belongs to --fsck (3d), which is the mode that owns the journal.
func TestListSurvivesARelativeSourcePath(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	// The program's own writer, so the line on disk has the shape the writer produces;
	// only the value of `src` is the invention.
	appendJournalRecord(t, s.uidDir, id, stateTrashed, "relative-name.txt")

	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitOK {
		t.Fatalf("--list over a record with a relative source exit = %d, want %d (stderr %q)", code, exitOK, errOut)
	}
	// There is no assertion here for "it did not panic", and there cannot be one: runOnce
	// calls run() in this same process, so a panic would take the test binary down and the
	// report would be a crash rather than a line of stderr. The exit code above is the
	// assertion, and M41 is the proof that it is load-bearing.
	if strings.Contains(out, id) {
		t.Errorf("a source that cannot be placed was treated as the working directory's:\n%s", out)
	}

	// Reachable, and shown with the path as recorded: the listing's job is to report what
	// the journal says, not to hide the record that cannot be placed.
	code, wide, errOut := runFrom(t, s.x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
	}
	line := lineWith(wide, id)
	if line == "" {
		t.Fatalf("an object with a relative source path is nowhere in the listing:\n%s", wide)
	}
	if !strings.Contains(line, "relative-name.txt") {
		t.Errorf("the relative source path was not printed as recorded, so the damage is invisible:\n%s", line)
	}
}

// TestListRefusesAnEmptyOperand closes the same accident from the other side. An empty string
// is a substring of every source path, and the scope of FR-50 stops applying as soon as an
// operand is given — so `--list ""`, which is what `--list "$FILTER"` becomes when the
// variable is unset, would have answered about the whole basket to a user who asked about the
// directory they are standing in. L-5 refuses an empty value for the same reason at the option
// side of the same command; an operand is no less able to arrive empty by accident.
func TestListRefusesAnEmptyOperand(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	for _, argv := range [][]string{{"--list", ""}, {"--list", "", "one.txt"}} {
		code, out, errOut := runFrom(t, s.x, argv...)
		if code != exitFailure {
			t.Errorf("trash %q exit = %d, want a refusal (stderr %q); it listed:\n%s",
				strings.Join(argv, " "), code, errOut, out)
			continue
		}
	}

	// The refusal is an error: exit 1, the reason in stderr, and nothing in stdout — a
	// listing that both refused and answered would be the silent widening again.
	code, out, errOut := runFrom(t, s.x, "--list", "")
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing on a refused listing", out)
	}
	if !strings.Contains(errOut, "empty operand") {
		t.Errorf("the refusal does not name the empty operand: %q", errOut)
	}
}
