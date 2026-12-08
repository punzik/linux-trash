package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The damaged journal, seen through `--purge`.
//
// This is the file where the journal is written by hand, and it is the only place in 3c that
// does: every other test builds the basket by moving things, because a test that invented the
// journal could pass against a reader that disagrees with the writer. Here the point *is* the
// disagreement — a record that says something the basket contradicts, or a record this program
// would never have written — and the only way to make one is to write it.
//
// The rule these tests hold the mode to is the one 3b settled (D3-10, D3-14) and 3c inherits: a
// record is an instruction only while it is readable and true about the basket. Where it is not,
// the answer is a per-record error naming the reason, the object stays where it was, and the
// journal is not told anything. The exception is D3-25, which is about a record that is true and
// simply has nothing left to remove.
//
// The safety half of D3-27 lives here too: a tree is taken apart by walking it, and a walk that
// followed one link out of the basket would delete something nobody named (NFR-4).

// appendRawRecord puts one line into the journal of a basket built by hand. The record is
// marshalled by the product's own type, so the only damage is the field the test asks for: a
// hand-written JSON string could fail for a reason that has nothing to do with what is measured.
func appendRawRecord(t *testing.T, uidDir string, rec indexRecord) {
	t.Helper()
	for _, d := range []string{uidDir, filepath.Dir(uidDir)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal the record: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(uidDir, indexName),
		os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open the journal: %v", err)
	}
	defer f.Close()
	if _, err := f.WriteString(string(line) + "\n"); err != nil {
		t.Fatalf("append the record: %v", err)
	}
}

// trashedRecord is the record the program's own writer produces, with the fields that decide
// what --purge may do with it.
func trashedRecord(id, src, utc string) indexRecord {
	return indexRecord{
		V: indexSchemaVersion, ID: byteString(id), Src: byteString(src), State: stateTrashed,
		UTC: utc, UID: os.Getuid(), GID: os.Getgid(), Mode: "0644", Type: "file", Size: 1,
	}
}

// TestPurgeOfAMissingObjectClosesTheRecord is D3-25 and the counting rule of D3-24: the record
// whose object has left the basket is purged like any other, because the record is what is being
// removed and leaving it behind would make --fsck the mandatory sequel to every clean-up. The
// question counts it as an object and promises no bytes for it, which is the half that matters:
// a line that said "2 objects, 4096 bytes" over an object that is already gone would be a lie in
// the one sentence a person answers.
func TestPurgeOfAMissingObjectClosesTheRecord(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "gone.txt"))
	moveTo(t, s.x, "gone.txt")
	id := listIDFor(t, s.x, "gone.txt")

	// The object leaves the basket behind the program's back, which is the state --list calls
	// `missing` and --fsck is written to settle.
	if err := os.Remove(filepath.Join(s.uidDir, id)); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := purgeFrom(t, s.x, "n\n", "--purge", id, "---presume-input-tty")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	// D3-24 in one line: the record counts as an object and is marked as the one with nothing
	// behind it, so the question does not promise bytes that are already gone.
	want := "trash: purge 1 object (1 of them missing), 0 bytes? "
	if errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if rec := lastRecord(t, s.uidDir, id); rec.State != stateTrashed {
		t.Errorf("the record is %q after a declined purge, want %q", rec.State, stateTrashed)
	}

	// With -f the record is closed and nothing else happens: there is no object to remove, so
	// there is no unlink and no flush, and the run exits 0 rather than reporting a failure.
	code, _, errOut = purgeFrom(t, s.x, "", "--purge", id, "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if rec := lastRecord(t, s.uidDir, id); rec.State != statePurged {
		t.Errorf("the record is %q, want %q", rec.State, statePurged)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 0 {
		t.Errorf("the basket holds %v, want it empty", names)
	}
}

func TestPurgeDoesNotSettleAStaleMissingSelection(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "present"))
	moveTo(t, s.x, "present")
	id := listIDFor(t, s.x, "present")
	rec := lastRecord(t, s.uidDir, id)
	fd := openPathForIndex(t, s.uidDir)
	journal, err := openIndex(fd, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	// The selection said absent, but the currently visible basket is not empty.
	err = purgeOne(purgeItem{rec: rec, present: false}, &trashDirs{uidFD: fd}, journal)
	journal.close()
	if err == nil || !strings.Contains(err.Error(), "object appeared after selection") {
		t.Errorf("stale selection was not refused: %v", err)
	}
	if rec := lastRecord(t, s.uidDir, id); rec.State != stateTrashed {
		t.Errorf("live object record changed to %q", rec.State)
	}
	if _, err := os.Stat(filepath.Join(s.uidDir, id)); err != nil {
		t.Errorf("live object changed: %v", err)
	}
}

// TestPurgeRefusesARecordThatIsNotATrash is the state gate of §3c: only `trashed` is an object
// in the basket, and every other state is answered with the reason the record is not a purge
// instruction. Acting on the strength of a record that describes something else is how a damaged
// journal becomes a damaged filesystem, and the object is left where it is in every case.
func TestPurgeRefusesARecordThatIsNotATrash(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  string
	}{
		{stateStaged, "did not complete"},
		{stateError, "never moved"},
		{stateRestored, "already restored"},
		{statePurged, "already purged"},
		{stateMissing, "not in the basket"},
		{"something-new", "unknown state"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			s := newListScratch(t)
			damagedRecord(t, s, "rec", tc.state, filepath.Join(s.x, "rec"), false)

			code, out, errOut := purgeFrom(t, s.x, "", "--purge", "rec", "-f")
			if code != exitFailure {
				t.Errorf("exit = %d, want %d", code, exitFailure)
			}
			if out != "" {
				t.Errorf("stdout = %q, want empty", out)
			}
			if !strings.Contains(errOut, tc.want) {
				t.Errorf("stderr = %q, want it to say %q", errOut, tc.want)
			}
			if !strings.Contains(errOut, quoteName("rec")) {
				t.Errorf("stderr = %q, want it to name the id", errOut)
			}
			// The object is still in the basket, and the journal still says what it said.
			if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 || names[0] != "rec" {
				t.Errorf("the basket holds %v, want the object left alone", names)
			}
			if rec := lastRecord(t, s.uidDir, "rec"); rec.State != tc.state {
				t.Errorf("the record is %q after a refusal, want %q", rec.State, tc.state)
			}
		})
	}
}

// TestPurgeOlderThanRefusesAnUnreadableStamp is D3-26: a record whose `utc` cannot be read is
// damage, and damage is reported rather than guessed at. "Unreadable therefore old enough" would
// delete objects on a guess, which is the one thing a filter must never do; --all takes the
// record anyway, because --all names a region and does not judge ages.
func TestPurgeOlderThanRefusesAnUnreadableStamp(t *testing.T) {
	s := newListScratch(t)
	appendRawRecord(t, s.uidDir, trashedRecord("bad-utc", filepath.Join(s.x, "bad.txt"), "yesterday"))
	writeFile(t, filepath.Join(s.uidDir, "bad-utc"))

	code, out, errOut := purgeFrom(t, s.x, "", "--purge", "--older-than=1d", "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if want := "recorded time that cannot be read"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 {
		t.Errorf("the basket holds %v, want the record left alone by a filter that cannot judge it",
			names)
	}
	if rec := lastRecord(t, s.uidDir, "bad-utc"); rec.State != stateTrashed {
		t.Errorf("the record is %q, want %q", rec.State, stateTrashed)
	}

	// The same record under --all: the region is named, so the age is not asked about.
	code, _, errOut = purgeFrom(t, s.x, "", "--purge", "bad-utc", "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if rec := lastRecord(t, s.uidDir, "bad-utc"); rec.State != statePurged {
		t.Errorf("the record is %q after a purge by id, want %q", rec.State, statePurged)
	}
}

// TestPurgeOfATreeDoesNotFollowASymlinkInsideIt is the safety half of D3-27 and the reason the
// walk resolves every child relative to a descriptor opened with O_NOFOLLOW: a tree moved with
// -r can hold links that point anywhere, and a purge that followed one would delete a file that
// was never named (NFR-4, AC-24). The link itself is removed, as the link it is.
func TestPurgeOfATreeDoesNotFollowASymlinkInsideIt(t *testing.T) {
	s := newListScratch(t)
	outside := filepath.Join(s.root, "outside.txt")
	writeFile(t, outside)
	writeFile(t, filepath.Join(s.y, "y-file.txt"))
	if err := os.MkdirAll(filepath.Join(s.x, "tree"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.x, "tree", "real.txt"))
	if err := os.Symlink(outside, filepath.Join(s.x, "tree", "link.txt")); err != nil {
		t.Fatal(err)
	}
	// A link to a directory is the sharper case: following it would walk into another directory
	// of the filesystem and empty it.
	if err := os.Symlink(s.y, filepath.Join(s.x, "tree", "dirlink")); err != nil {
		t.Fatal(err)
	}
	// A link whose target does not exist is removed as a name, not reported as damage.
	if err := os.Symlink(filepath.Join(s.root, "nowhere"), filepath.Join(s.x, "tree", "dangling")); err != nil {
		t.Fatal(err)
	}
	moveTo(t, s.x, "tree")
	id := listIDFor(t, s.x, "tree")

	code, _, errOut := purgeFrom(t, s.x, "", "--purge", id, "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 0 {
		t.Errorf("the basket holds %v after purging the tree, want it empty", names)
	}
	if body, err := os.ReadFile(outside); err != nil || string(body) != "x" {
		t.Errorf("the purge followed a link out of the basket: content %q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(s.y, "y-file.txt")); err != nil {
		t.Errorf("the purge walked into a linked directory: %v", err)
	}
	// And the links are gone from the basket with the tree, which is what "removed as links"
	// means: the name is unlinked, not opened.
	if _, err := os.Lstat(filepath.Join(s.uidDir, id)); !os.IsNotExist(err) {
		t.Errorf("the tree is still in the basket: %v", err)
	}
}

// TestPurgeSelectionJudgesTheJournalUnderTheLock is D3-22 tested where the rule lives. The race
// itself cannot be staged from one process — the journal lock is taken before the read and held
// through the last deletion, so nothing can change the journal underneath a run — and what is
// pinned here is the contract the loop depends on: an id the journal no longer holds comes back
// as unknown, a record the snapshot says is not a `trashed` object is handed over and refused by
// the state gate rather than dropped silently, and a record whose object has left the basket is
// handed over with the basket's own answer about it (D3-25).
func TestPurgeSelectionJudgesTheJournalUnderTheLock(t *testing.T) {
	records := map[string]indexRecord{
		"a.txt": trashedRecord("a.txt", "/work/a.txt", "2026-01-01T00:00:00Z"),
		// Somebody else restored this one while the run was reading: the snapshot says so.
		"b.txt": {ID: byteString("b.txt"), Src: byteString("/work/b.txt"), State: stateRestored},
		// The record is true and the object is gone: the basket's answer is the interesting one.
		"d.txt": trashedRecord("d.txt", "/work/d.txt", "2026-01-01T00:00:00Z"),
	}
	present := map[string]bool{"a.txt": true, "d.txt": false}

	o := newOptions()
	o.operands = []string{"a.txt", "b.txt", "c.txt", "d.txt"}
	items, unknown, damaged := selectPurgeItems(records, present, o, time.Now())

	if len(unknown) != 1 || unknown[0] != "c.txt" {
		t.Errorf("unknown = %v, want the one id the journal does not hold", unknown)
	}
	if len(damaged) != 0 {
		t.Errorf("damaged = %v, want nothing: no filter was asked about ages", damaged)
	}
	if len(items) != 3 {
		t.Fatalf("%d items, want 3: %v", len(items), items)
	}
	// Bytewise by id, so the first failure a run reports is the first in listing order.
	if string(items[0].rec.ID) != "a.txt" || string(items[1].rec.ID) != "b.txt" ||
		string(items[2].rec.ID) != "d.txt" {
		t.Errorf("items are %v, want a.txt, b.txt, d.txt in that order", items)
	}
	if err := purgeableState(items[0]); err != nil {
		t.Errorf("the trashed record was refused: %v", err)
	}
	if !items[0].present {
		t.Error("the basket's answer about a.txt is absent, want present")
	}
	if err := purgeableState(items[1]); err == nil ||
		!strings.Contains(err.Error(), "already restored") {
		t.Errorf("the restored record was %v, want a refusal saying it was already restored", err)
	}
	// D3-25 in one line: the record whose object has left the basket is still an item, and the
	// write side acts on the basket's answer rather than on the record's.
	if items[2].present {
		t.Error("d.txt is reported present, want the basket's own answer")
	}
	if err := purgeableState(items[2]); err != nil {
		t.Errorf("the missing object's record was refused: %v", err)
	}
}

// TestPurgeOfAnEmptyOperandListIsAUsageError is the shape of FR-55's first sentence seen from
// the parser: `--purge` with nothing after it is not "purge everything" and not "purge nothing",
// it is a command line that did not say what to do.
func TestPurgeOfAnEmptyOperandListIsAUsageError(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, _, errOut := purgeFrom(t, s.x, "", "--purge")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if want := "--purge requires an id, --all or --older-than"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 {
		t.Errorf("the basket holds %v, want the object untouched", names)
	}
}

// TestPurgeAllNamesTheRecordsItCannotPurge is D3-28, and it is D3-16 applied to the sibling mode:
// --all names every live record, so a record the state gate cannot purge is answered on stderr
// with its reason and makes the run a failure, while the rest of the selection is still purged.
// A --all that took only `trashed` left the other records out of the run in silence, and a run
// over nothing but a staged record said "holds no objects" over a basket whose object was still
// there.
func TestPurgeAllNamesTheRecordsItCannotPurge(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "live.txt"))
	moveTo(t, s.x, "live.txt")
	liveID := listIDFor(t, s.x, "live.txt")
	// D3-1: the move was journalled and did not complete, so whether the object is in the basket
	// is a fact --fsck settles, and --purge has no mandate to guess it.
	damagedRecord(t, s, "stuck", stateStaged, filepath.Join(s.x, "stuck.txt"), false)

	code, _, errOut := purgeFrom(t, s.x, "", "--purge", "--all", "-f")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d: a record the run could not purge is a failure", code, exitFailure)
	}
	if !strings.Contains(errOut, "did not complete") || !strings.Contains(errOut, quoteName("stuck")) {
		t.Errorf("stderr = %q, want the staged record answered with its reason and its id", errOut)
	}
	// The refusal is per record, not per run: the object that could be purged was.
	if rec := lastRecord(t, s.uidDir, liveID); rec.State != statePurged {
		t.Errorf("the trashed record is %q, want %q", rec.State, statePurged)
	}
	if rec := lastRecord(t, s.uidDir, "stuck"); rec.State != stateStaged {
		t.Errorf("the staged record is %q after the run, want it left as it was", rec.State)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 || names[0] != "stuck" {
		t.Errorf("the basket holds %v, want the staged object left alone", names)
	}
}

// TestPurgeQuestionCountsOnlyWhatWillBeDeleted is D3-28's other half: the state gate runs before
// the question, so the question promises what the run will do, not what the selection happens to
// hold. The staged record in this fixture is selected and counted nowhere.
func TestPurgeQuestionCountsOnlyWhatWillBeDeleted(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "live.txt"))
	moveTo(t, s.x, "live.txt")
	damagedRecord(t, s, "stuck", stateStaged, filepath.Join(s.x, "stuck.txt"), false)

	code, _, errOut := purgeFrom(t, s.x, "n\n", "--purge", "--all", "---presume-input-tty")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if !strings.Contains(errOut, "trash: purge 1 object") {
		t.Errorf("stderr = %q, want the question to count the record it will purge", errOut)
	}
	if strings.Contains(errOut, "purge 2 object") {
		t.Errorf("stderr = %q: the question promised a record the gate refuses", errOut)
	}
}

// TestPurgeRefusesWithoutATerminalOnlyWhenThereIsSomethingToAsk: the "use -f" answer names what
// -f would change, and with nothing deletable in the selection it points at an answer that says
// there is nothing to do. The per-record reason is the whole answer here.
func TestPurgeRefusesWithoutATerminalOnlyWhenThereIsSomethingToAsk(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "old", stateRestored, filepath.Join(s.x, "old.txt"), true)

	code, _, errOut := purgeFrom(t, s.x, "", "--purge", "old")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if strings.Contains(errOut, "stdin is not a terminal") {
		t.Errorf("stderr = %q: there was nothing to ask about, so -f is not the answer", errOut)
	}
	if !strings.Contains(errOut, "already restored") {
		t.Errorf("stderr = %q, want the reason the record stays", errOut)
	}
}
