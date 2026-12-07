package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-22 (FR-56, FR-44): the basket checked against its own journal.
//
// The fixture is built the way every basket test in this repository builds it: the
// program's own move writes the journal, and damage is added by hand afterwards — an
// object taken out of the basket, an object the journal never heard of, a record a
// crash leaves behind, a line that is not a record. That is the whole point of the
// mode: it reads a journal that something else has broken, and the tests must not
// pre-repair it on the way in.
//
// What AC-22 asks of the check is that every kind of damage is reported and the exit
// code says so (FR-56 rev.29), and what D3-31 adds is the fifth kind: a record whose
// state this program never writes. The compaction half is in fsckcompact_test.go.

// TestAC22CleanBasketIsSilentAndExitZero is the other half of the exit code: a basket
// that agrees with its journal answers nothing, because "clean" and "I found
// something" have to be told apart by more than the presence of text (FR-56).
func TestAC22CleanBasketIsSilentAndExitZero(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--fsck")
	if code != exitOK {
		t.Fatalf("--fsck on a clean basket exit = %d, want %d (stderr %q)", code, exitOK, errOut)
	}
	if out != "" {
		t.Errorf("--fsck on a clean basket printed %q, want silence", out)
	}
	if errOut != "" {
		t.Errorf("--fsck on a clean basket wrote %q to stderr, want silence", errOut)
	}
}

// TestAC22ReportsEveryKindOfDamage is the check AC-22 names: one basket, every kind
// of damage at once, and each one answered by name. The kinds are asserted
// individually rather than by count: a report that merged two findings into one line
// would still be "one line of output".
func TestAC22ReportsEveryKindOfDamage(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	missingID := listIDFor(t, s.x, "one.txt")

	// 1. missing: the object is taken out of the basket by hand and the record stays.
	if err := os.Remove(filepath.Join(s.uidDir, missingID)); err != nil {
		t.Fatal(err)
	}
	// 2. orphan: an object the journal never heard of.
	orphanID := "260101000000-orphan"
	if err := os.WriteFile(filepath.Join(s.uidDir, orphanID), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 3. staged: the record a crash between the two phases of FR-42 leaves behind.
	stagedID := "260101000000-staged"
	appendJournalRecord(t, s.uidDir, stagedID, stateStaged, "/x/staged.txt")
	// 4. a state this program never writes, with its object present: the record
	// names a source, so this is reported as the unknown state it is (D3-31).
	shinyID := "260101000000-shiny"
	appendJournalRecord(t, s.uidDir, shinyID, "shiny", "/x/shiny.txt")
	if err := os.WriteFile(filepath.Join(s.uidDir, shinyID), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 5. malformed: a line that is not a record. The message is FR-44's own and the
	// reader has already printed it; --fsck counts it (D3-31).
	f, err := os.OpenFile(filepath.Join(s.uidDir, "index.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, "{not a record"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.x, "--fsck")
	if code != exitFailure {
		t.Fatalf("--fsck on a damaged basket exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	for _, want := range []string{
		"missing: " + quoteName(missingID) + ": the recorded object is not in the basket",
		"orphan: " + quoteName(orphanID),
		"staged: " + quoteName(stagedID) + ": operation did not complete (state staged)",
		"unknown: " + quoteName(shinyID) + ": unknown state 'shiny' in the index",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report is missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "skipping malformed line") {
		t.Errorf("stderr = %q, want the FR-44 message for the malformed line", errOut)
	}
}

// TestFsckReportsStagedWithItsObjectPresent pins the combination the crash test's
// basket shape produces and no fixture had (review 4a, NEW-3): a staged record whose
// object is already in the basket — the state a SIGKILL leaves in the rename→commit
// gap. The answer is the staged finding alone: `missing` names completed moves whose
// object is gone, and `orphan` names objects no record knows — neither fits a record
// that is here and an object that has a record.
func TestFsckReportsStagedWithItsObjectPresent(t *testing.T) {
	s := newListScratch(t)
	stagedID := "260101000000-staged-present"
	damagedRecord(t, s, stagedID, stateStaged, "/x/one.txt", false)

	code, out, errOut := runFrom(t, s.x, "--fsck")
	if code != exitFailure {
		t.Fatalf("--fsck with a staged record exit = %d, want %d (stdout %q, stderr %q)",
			code, exitFailure, out, errOut)
	}
	if want := "staged: " + quoteName(stagedID) + ": operation did not complete (state staged)"; !strings.Contains(out, want) {
		t.Errorf("the report is missing %q:\n%s", want, out)
	}
	for _, notWant := range []string{"missing: ", "orphan: "} {
		if strings.Contains(out, notWant) {
			t.Errorf("the report contains %q, which a staged record with its object present must not produce:\n%s", notWant, out)
		}
	}
}

// TestFsckIsReadOnlyWithoutCompact is the read-only half of FR-56, checked the way
// AC-25 checks dry-run and TestListIsReadOnly checks --list: the fingerprint of the
// basket is the same before and after, damage and all. A check that repaired what it
// found without being asked would be a mode changing the user's data on a question.
func TestFsckIsReadOnlyWithoutCompact(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	if err := os.Remove(filepath.Join(s.uidDir, listIDFor(t, s.x, "one.txt"))); err != nil {
		t.Fatal(err)
	}

	before := listBasketState(t, s.uidDir)
	code, out, _ := runFrom(t, s.x, "--fsck")
	after := listBasketState(t, s.uidDir)

	if code != exitFailure {
		t.Fatalf("--fsck over a missing object exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if before != after {
		t.Errorf("--fsck changed the basket without --compact:\nbefore %s\nafter %s", before, after)
	}
	if !strings.Contains(out, "missing:") {
		t.Errorf("the report lost the missing finding: %q", out)
	}
}

// TestFsckOnAbsentBasketSaysSoAndCreatesNothing: a filesystem that never had a
// basket has no discrepancies, and a mode that reports must not build the thing it
// reports on — the rule --list follows (FR-50) and --fsck inherits.
func TestFsckOnAbsentBasketSaysSoAndCreatesNothing(t *testing.T) {
	s := newListScratch(t)

	code, out, errOut := runFrom(t, s.x, "--fsck")
	if code != exitOK {
		t.Fatalf("--fsck without a basket exit = %d, want %d (stderr %q)", code, exitOK, errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q, want silence", out)
	}
	if !strings.Contains(errOut, "nothing to check") {
		t.Errorf("stderr = %q, want the absent-basket line", errOut)
	}
	if _, err := os.Lstat(filepath.Join(s.root, trashDirName)); !os.IsNotExist(err) {
		t.Errorf("--fsck created %s: %v", trashDirName, err)
	}
}

// TestFsckRefusesOperands is D3-38: an operand names nothing --fsck could act on,
// and accepting it silently would be the "accepted and ignored" option this program
// refuses everywhere else (FR-30, NFR-4).
func TestFsckRefusesOperands(t *testing.T) {
	s := newListScratch(t)

	code, _, errOut := runFrom(t, s.x, "--fsck", "one.txt")
	if code != exitFailure {
		t.Fatalf("--fsck with an operand exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut, "--fsck takes no operands") {
		t.Errorf("stderr = %q, want the refusal of D3-38", errOut)
	}
}

// TestFsckDoesNotStopAtMalformed is M30: a broken line costs its own record, and
// the rest of the journal is still checked (FR-44). The damage is placed *after*
// the broken line on purpose — a reader that returned at the first one would report
// the rest of the journal as clean, which is the failure this test exists for.
func TestFsckDoesNotStopAtMalformed(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The order is the point: the broken line comes *first*, and the damage is in
	// the record after it. A reader that returned at the first malformed line would
	// never see the record below, report nothing, and exit clean (M30).
	if err := os.WriteFile(journalPath(s), []byte("garbage line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := "260101000000-after-the-garbage"
	appendJournalRecord(t, s.uidDir, id, stateTrashed, "/x/after-the-garbage.txt")

	code, out, errOut := runFrom(t, s.x, "--fsck")
	if code != exitFailure {
		t.Fatalf("--fsck exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if !strings.Contains(out, "missing: "+quoteName(id)) {
		t.Errorf("the finding after the malformed line was lost:\n%s", out)
	}
	if !strings.Contains(errOut, "skipping malformed line") {
		t.Errorf("stderr = %q, want the FR-44 message", errOut)
	}
}

// TestFsckUnreadableJournalIsAnError is the rev.29 sentence of FR-56: a basket the
// check could not read is a report, not a silence — "clean" would be the one answer
// this mode is not allowed to give without having looked.
func TestFsckUnreadableJournalIsAnError(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	// The journal is replaced by a dangling symlink: the reader opens it with
	// O_NOFOLLOW and gets ELOOP, which is the "could not read" FR-56 names.
	journal := filepath.Join(s.uidDir, "index.jsonl")
	if err := os.Rename(journal, journal+".keep"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.uidDir, "nowhere"), journal); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Remove(journal)
		_ = os.Rename(filepath.Join(s.uidDir, "index.jsonl.keep"), journal)
	})

	code, out, errOut := runFrom(t, s.x, "--fsck")
	if code != exitFailure {
		t.Fatalf("--fsck over an unreadable journal exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if !strings.Contains(errOut, "cannot open") {
		t.Errorf("stderr = %q, want the open failure named", errOut)
	}
}

// TestFsckReportsContradictingRecords covers the two contradictions the §8 tails of
// 3b hand to --fsck as the owner: a record that says the object never moved with the
// object in the basket, and the mirror — a `missing` record with the object back.
func TestFsckReportsContradictingRecords(t *testing.T) {
	s := newListScratch(t)
	// The records are appended by hand, so the basket is built by hand too: the
	// contradiction tests are about journal lines, not about a move.
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}

	errID := "260101000000-nevermoved"
	appendJournalRecord(t, s.uidDir, errID, stateError, "/x/nevermoved.txt")
	if err := os.WriteFile(filepath.Join(s.uidDir, errID), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	goneID := "260101000000-comback"
	appendJournalRecord(t, s.uidDir, goneID, stateMissing, "/x/comback.txt")
	if err := os.WriteFile(filepath.Join(s.uidDir, goneID), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.x, "--fsck")
	if code != exitFailure {
		t.Fatalf("--fsck exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if !strings.Contains(out, "conflict: "+quoteName(errID)+": the record says the object was never moved (state error) but it is in the basket") {
		t.Errorf("the error contradiction is not reported:\n%s", out)
	}
	if !strings.Contains(out, "conflict: "+quoteName(goneID)+": the record says the object is gone (state missing) but it is in the basket") {
		t.Errorf("the missing contradiction is not reported:\n%s", out)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want silence", errOut)
	}
}

// TestListShowsWhatTheJournalNames is D3-37, the --list half of the §8 tails: a
// record with a state this program never writes is shown with that state and is not
// an orphan, and a `missing` record — which 3d's compaction starts writing — is
// shown with its verdict. Neither may vanish from the listing, because a listing
// that hid the damage would hide the thing --fsck was run to find.
func TestListShowsWhatTheJournalNames(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}

	shinyID := "260101000000-shiny"
	appendJournalRecord(t, s.uidDir, shinyID, "shiny", "/x/shiny.txt")
	if err := os.WriteFile(filepath.Join(s.uidDir, shinyID), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingID := "260101000000-gone"
	appendJournalRecord(t, s.uidDir, missingID, stateMissing, "/x/gone.txt")

	_, out, errOut := runFrom(t, s.x, "--list", "--all", "--json")
	if errOut != "" {
		t.Fatalf("--list --json wrote %q to stderr", errOut)
	}
	byID := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line is not JSON (%v): %s", err, line)
		}
		var id string
		if err := json.Unmarshal([]byte(line), &struct {
			ID *string `json:"id"`
		}{&id}); err != nil {
			t.Fatal(err)
		}
		byID[id] = rec
	}

	shiny := byID[shinyID]
	if shiny == nil {
		t.Fatalf("the record with the unknown state vanished from the listing:\n%s", out)
	}
	if shiny["state"] != "shiny" {
		t.Errorf("the state is %v, want the word the journal wrote", shiny["state"])
	}
	if _, ok := shiny["orphan"]; ok {
		t.Errorf("a record that names the object is reported as an orphan: %v", shiny)
	}
	gone := byID[missingID]
	if gone == nil {
		t.Fatalf("the missing record vanished from the listing:\n%s", out)
	}
	if gone["state"] != stateMissing || gone["missing"] != true {
		t.Errorf("the missing record is %v, want state %q with missing:true", gone, stateMissing)
	}
}

// TestFsckStateMissingFilterFindsCompactedRecords is the filter half of the same
// tail: after the compaction of 3d writes `state:"missing"`, `--state=missing`
// finds those records — the filter was written for the mark, and the mark is what
// a compacted record now carries.
func TestFsckStateMissingFilterFindsCompactedRecords(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")
	if err := os.Remove(filepath.Join(s.uidDir, id)); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (the missing record is a finding, stderr %q)",
			code, exitFailure, errOut)
	}
	_, out, errOut := runFrom(t, s.x, "--list", "--all", "--state=missing")
	if errOut != "" {
		t.Fatalf("--list wrote %q to stderr", errOut)
	}
	if !strings.Contains(out, id) {
		t.Errorf("--state=missing did not find the compacted record %s:\n%s", id, out)
	}
}
