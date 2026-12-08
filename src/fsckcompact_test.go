package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The compaction half of AC-22 (FR-45, FR-44): --fsck --compact rewrites the journal
// and nothing else. The rules it must obey are D3-33's, and the gate for them is the
// specification's own sentence: trashed records survive, restored/purged go, the file
// does not grow, and everything that was restorable still is.
//
// The journal is read back through readIndex — the program's own reader — so a test
// that agreed with a different reading of the same file would fail here rather than
// pass against two rules.

// journalPath is the index.jsonl of one scratch basket.
func journalPath(s listScratch) string { return filepath.Join(s.uidDir, "index.jsonl") }

// TestAC22CompactKeepsTrashedDropsSettled is the AC-22 sentence in one test: the
// trashed record of a live object survives the rewrite, and the settled records the
// compaction is allowed to drop are gone from the file.
func TestAC22CompactKeepsTrashedDropsSettled(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")
	appendJournalRecord(t, s.uidDir, "260101000000-settled-r", stateRestored, "/nowhere")
	appendJournalRecord(t, s.uidDir, "260101000000-settled-p", statePurged, "/nowhere")

	code, out, errOut := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitOK {
		t.Fatalf("--fsck --compact exit = %d, want %d (stdout %q, stderr %q)", code, exitOK, out, errOut)
	}
	raw, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), id) {
		t.Errorf("the trashed record of the live object did not survive:\n%s", raw)
	}
	for _, gone := range []string{"settled-r", "settled-p"} {
		if strings.Contains(string(raw), gone) {
			t.Errorf("the settled record %s survived the compaction:\n%s", gone, raw)
		}
	}
}

// TestAC22IndexNotLargerAfterCompact is the size clause of AC-22, measured on a
// journal with everything the compaction touches in it at once: settled records, a
// malformed line, and a trashed record whose object is gone (the one rewrite the
// compaction makes, and the reason "missing" is the same length as "trashed").
func TestAC22IndexNotLargerAfterCompact(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	if err := os.Remove(filepath.Join(s.uidDir, listIDFor(t, s.x, "one.txt"))); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.x, "two.txt"))
	moveTo(t, s.x, "two.txt")
	appendJournalRecord(t, s.uidDir, "260101000000-settled", statePurged, "/nowhere")
	f, err := os.OpenFile(journalPath(s), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not a record\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	before, err := os.Stat(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (the missing record is a finding; stderr %q)",
			code, exitFailure, errOut)
	}
	after, err := os.Stat(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() > before.Size() {
		t.Errorf("the index grew from %d to %d bytes", before.Size(), after.Size())
	}
}

// TestAC22EverythingRestorableAfterCompact is M28's kill and the gate sentence of
// the plan: after the compaction, everything that was restorable still comes back.
func TestAC22EverythingRestorableAfterCompact(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	writeFile(t, filepath.Join(s.x, "two.txt"))
	moveTo(t, s.x, "one.txt", "two.txt")
	idOne := listIDFor(t, s.x, "one.txt")
	idTwo := listIDFor(t, s.x, "two.txt")
	appendJournalRecord(t, s.uidDir, "260101000000-settled", stateRestored, "/nowhere")

	if code, out, errOut := runFrom(t, s.x, "--fsck", "--compact"); code != exitOK {
		t.Fatalf("--fsck --compact exit = %d, want %d (stdout %q, stderr %q)", code, exitOK, out, errOut)
	}
	for _, id := range []string{idOne, idTwo} {
		code, out, errOut := runFrom(t, s.x, "--restore="+id)
		if code != exitOK {
			t.Fatalf("--restore %s after compaction exit = %d (stdout %q, stderr %q)", id, code, out, errOut)
		}
	}
	for _, name := range []string{"one.txt", "two.txt"} {
		if _, err := os.Lstat(filepath.Join(s.x, name)); err != nil {
			t.Errorf("%s did not come back: %v", name, err)
		}
	}
}

// TestCompactIsIdempotent is the plan's gate line: a second compaction changes
// nothing. D3-33 honours it by construction — nothing to drop and nothing to rewrite
// means no write at all — and this is where that construction is checked, on the
// bytes rather than on a promise.
func TestCompactIsIdempotent(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	if err := os.Remove(filepath.Join(s.uidDir, listIDFor(t, s.x, "one.txt"))); err != nil {
		t.Fatal(err)
	}
	appendJournalRecord(t, s.uidDir, "260101000000-settled", statePurged, "/nowhere")

	if code, _, errOut := runFrom(t, s.x, "--fsck", "--compact"); code != exitFailure {
		t.Fatalf("first --fsck --compact exit = %d, want %d (the missing record is a finding; stderr %q)",
			code, exitFailure, errOut)
	}
	first, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	// The second run finds nothing left to fix — the record says `missing` now, which
	// is settled — so it exits clean, and the journal must be the same bytes.
	if code, _, errOut := runFrom(t, s.x, "--fsck", "--compact"); code != exitOK {
		t.Fatalf("second --fsck --compact exit = %d, want %d (stderr %q)", code, exitOK, errOut)
	}
	again, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(again) {
		t.Errorf("the second compaction changed the journal:\n%s\n---\n%s", first, again)
	}
}

// TestCompactResolvesTrashedWithoutObject is the one judgement the compaction makes
// (D3-33): the record of an object that is gone says `missing` afterwards — the
// verdict --fsck itself printed — and every consumer of that state answers it:
// --list shows the mark, --state=missing finds it, and --purge refuses the record
// with the reason purgeableState owes it.
func TestCompactResolvesTrashedWithoutObject(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")
	if err := os.Remove(filepath.Join(s.uidDir, id)); err != nil {
		t.Fatal(err)
	}

	if code, _, errOut := runFrom(t, s.x, "--fsck", "--compact"); code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}

	fd := openPathForIndex(t, s.uidDir)
	recs, err := readIndex(fd, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if recs[id].State != stateMissing {
		t.Errorf("the record state is %q, want %q", recs[id].State, stateMissing)
	}

	_, out, _ := runFrom(t, s.x, "--list", "--all")
	if !strings.Contains(out, id) || !strings.Contains(out, "["+stateMissing+"]") {
		t.Errorf("the listing does not show the missing verdict:\n%s", out)
	}

	code, _, errOut := runFrom(t, s.x, "--purge", "-f", id)
	if code != exitFailure {
		t.Fatalf("--purge of a missing record exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut, "the object is not in the basket (state missing)") {
		t.Errorf("stderr = %q, want the state-missing reason", errOut)
	}
}

// TestCompactRemovesALeftover is D3-34's cleanup: a temporary file left by an
// interrupted compaction has a name the next run finds, and the run proceeds —
// O_EXCL would otherwise turn the next compaction into an error it could avoid.
// The leftover is also an object in the basket, so the run reports it as an orphan
// and exits 1: the cleanup is not a silence about what was found.
func TestCompactRemovesALeftover(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	if err := os.WriteFile(filepath.Join(s.uidDir, compactTmpName), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	appendJournalRecord(t, s.uidDir, "260101000000-settled", statePurged, "/nowhere")

	code, out, errOut := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitFailure {
		t.Fatalf("--fsck --compact over a leftover exit = %d, want %d (the leftover is an orphan; stderr %q)",
			code, exitFailure, errOut)
	}
	if !strings.Contains(out, "orphan:") {
		t.Errorf("the leftover was not reported as an orphan:\n%s", out)
	}
	if _, err := os.Lstat(filepath.Join(s.uidDir, compactTmpName)); !os.IsNotExist(err) {
		t.Errorf("the temporary file %s is still there: %v", compactTmpName, err)
	}
	raw, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "settled") {
		t.Errorf("the compaction did not run over the leftover:\n%s", raw)
	}
}

// TestCompactRefusesOverADirectoryLeftover is the same cleanup with the failure
// kept: a directory under the temporary name is not the program's to remove (the
// unlink removes names, never directories — D3-27's primitive set), so the run says
// so and the journal is untouched.
func TestCompactRefusesOverADirectoryLeftover(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	if err := os.Mkdir(filepath.Join(s.uidDir, compactTmpName), 0o700); err != nil {
		t.Fatal(err)
	}
	// A settled record gives the compaction something to do: the cleanup of the
	// leftover is part of a run that rewrites, and a run with nothing to rewrite
	// never reaches it (the leftover is then simply an orphan to report).
	appendJournalRecord(t, s.uidDir, "260101000000-settled", statePurged, "/nowhere")
	before, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitFailure {
		t.Fatalf("--fsck --compact over a directory leftover exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut, "leftover") {
		t.Errorf("stderr = %q, want the leftover named", errOut)
	}
	after, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("the journal changed although the compaction failed:\n%s\n---\n%s", before, after)
	}
}

// TestCompactDoesNotCreateAnAbsentJournal keeps --fsck honest about what it creates:
// a basket with objects and no journal has orphans to report, and the compaction has
// nothing to compact — an empty journal created out of nothing would be the mode
// building the file it reports on.
func TestCompactDoesNotCreateAnAbsentJournal(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.uidDir, "260101000000-orphan"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitFailure {
		t.Fatalf("--fsck --compact without a journal exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if !strings.Contains(out, "orphan:") {
		t.Errorf("the orphan was not reported:\n%s", out)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want silence", errOut)
	}
	if _, err := os.Lstat(journalPath(s)); !os.IsNotExist(err) {
		t.Errorf("--fsck --compact created the journal: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(s.uidDir, compactTmpName)); !os.IsNotExist(err) {
		t.Errorf("a temporary file was left behind: %v", err)
	}
}

// TestCompactKeepsIDBytes is NFR-8 through the rewrite: the one line the compaction
// re-encodes must give the name back byte for byte, or the compaction would corrupt
// the very journal it cleans (the byteString convention of indexname.go, applied to the
// record the compaction writes).
func TestCompactKeepsIDBytes(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "260101000000-cafe\xe9.txt"
	appendJournalRecord(t, s.uidDir, id, stateTrashed, "/x/cafe\xe9.txt")

	code, _, errOut := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (the record is missing; stderr %q)", code, exitFailure, errOut)
	}
	raw, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `\u00e9`) {
		t.Errorf("the byte 0xE9 was not written back as its one-byte escape:\n%s", raw)
	}
	if strings.Contains(string(raw), `\ufffd`) {
		t.Errorf("the rewrite replaced the byte with U+FFFD:\n%s", raw)
	}
}

// TestCompactSwapsTheStateInTheBytes is the byte-level promise of D3-33: the one
// rewrite the compaction makes swaps the state token in the line's own bytes and
// changes nothing else — not the escaping, not the field order, not the absence of a
// trailing newline. The journal here is hand-written and carries everything a re-encode
// would have altered: a literal "&" (encoding/json escapes it as \u0026), and a last
// line without the newline the writer would have appended. AC-22 counts bytes, and
// the size may only go down.
func TestCompactSwapsTheStateInTheBytes(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"v":1,"id":"260101000000-amp.txt","src":"/x/amp.txt","state":"trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":0,"dev":0,"ino":0,"nlink":1,"err":"a&b<c>d"}`
	if err := os.WriteFile(journalPath(s), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _, _ := runFrom(t, s.x, "--fsck", "--compact")
	if code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (the missing record is reported first)", code, exitFailure)
	}
	raw, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(line, `"state":"trashed"`, `"state":"missing"`, 1)
	if string(raw) != want {
		t.Errorf("the journal is not the input with only the state swapped:\n got %q\nwant %q", raw, want)
	}
	// And the swapped journal satisfies the check it was written for.
	if code, _, _ := runFrom(t, s.x, "--fsck"); code != exitOK {
		t.Errorf("--fsck after --compact exit = %d, want %d", code, exitOK)
	}
}

// TestCompactDropsMalformedEvenWhenNothingElseChanges is the unconditional half of
// D3-33's first rule: the malformed lines go even when every good line is kept as it
// is. A journal of damage and one good line compacts to the good line, byte for byte;
// a journal of nothing but damage compacts to empty, and the --fsck that follows
// exits 0 instead of reporting the same damage on every run forever.
func TestCompactDropsMalformedEvenWhenNothingElseChanges(t *testing.T) {
	// Damage only.
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath(s), []byte("not json at all\n\n{\"v\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runFrom(t, s.x, "--fsck", "--compact"); code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (the damage is reported first)", code, exitFailure)
	}
	raw, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 {
		t.Errorf("the malformed-only journal compacted to %q, want an empty file", raw)
	}
	if code, _, _ := runFrom(t, s.x, "--fsck"); code != exitOK {
		t.Errorf("--fsck after --compact exit = %d, want %d", code, exitOK)
	}

	// Damage after one good line: the good line must survive byte for byte.
	s2 := newListScratch(t)
	writeFile(t, filepath.Join(s2.x, "one.txt"))
	moveTo(t, s2.x, "one.txt")
	id := listIDFor(t, s2.x, "one.txt")
	appendJournalRecord(t, s2.uidDir, id, stateTrashed, filepath.Join(s2.x, "one.txt"))
	good, err := os.ReadFile(journalPath(s2))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(journalPath(s2), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("garbage\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if code, _, _ := runFrom(t, s2.x, "--fsck", "--compact"); code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (the malformed line is reported)", code, exitFailure)
	}
	after, err := os.ReadFile(journalPath(s2))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(good) {
		t.Errorf("the good line did not survive the compaction:\n got %q\nwant %q", after, good)
	}
	if code, _, _ := runFrom(t, s2.x, "--fsck"); code != exitOK {
		t.Errorf("--fsck after --compact exit = %d, want %d", code, exitOK)
	}
}

// TestCompactKeepsAJournalItDidNotWrite states the boundary of the token swap: the
// token is the one this program's writer emits. A hand-written journal that spells
// the field with spaces ("state": "trashed") is neither re-encoded — that would
// break the byte-for-byte rule — nor swapped: the line is kept as it is, and --fsck
// keeps reporting the record, which is the honest answer for bytes this program did
// not write.
func TestCompactKeepsAJournalItDidNotWrite(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"v":1,"id":"260101000000-spaced.txt","src":"/x/spaced.txt","state": "trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":0,"dev":0,"ino":0,"nlink":1}` + "\n"
	if err := os.WriteFile(journalPath(s), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, _, _ := runFrom(t, s.x, "--fsck", "--compact"); code != exitFailure {
		t.Fatalf("--fsck --compact exit = %d, want %d (the missing record is reported)", code, exitFailure)
	}
	raw, err := os.ReadFile(journalPath(s))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != line {
		t.Errorf("the journal this program did not write was rewritten:\n got %q\nwant %q", raw, line)
	}
	if code, _, _ := runFrom(t, s.x, "--fsck"); code != exitFailure {
		t.Errorf("--fsck exit = %d, want %d (the record is still reported)", code, exitFailure)
	}
}
