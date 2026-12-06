package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The damaged journal, seen through `--restore`.
//
// This is the file where the journal is written by hand, and it is the only place in 3b that
// does: every other test builds the basket by moving things, because a test that invented the
// journal could pass against a reader that disagrees with the writer. Here the point *is* the
// disagreement — a record that says something the basket contradicts, or a record this program
// would never have written — and the only way to make one is to write it.
//
// The rule all of these tests hold the mode to is D3-10/D3-12/D3-14: a record is an
// instruction only while it is both readable and true about the basket. Where it is not, the
// answer is a per-record error naming the reason (FR-53), the object stays where it was, and
// the journal is not told anything.

// damagedRecord puts one record and its object into an otherwise untouched basket: the id is
// in the journal with the state and source the test asks for, and the object of that name is
// in the basket directory. `absent` writes the record without the object, which is the shape
// --list calls `missing`.
func damagedRecord(t *testing.T, s listScratch, id, state, src string, absent bool) {
	t.Helper()
	// The basket has to exist before a record can be written into it, and here it is made by
	// hand: the whole point of these fixtures is a journal the program never wrote. The mode is
	// the one the program gives its own basket, so the FR-26 checks the modes are there for
	// still pass and the test is refused for the reason it is trying to reach.
	for _, d := range []string{s.uidDir, filepath.Join(s.root, trashDirName)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	appendJournalRecord(t, s.uidDir, id, state, src)
	if absent {
		return
	}
	writeFile(t, filepath.Join(s.uidDir, id))
}

// TestRestoreRefusesARecordWithNoSourcePath is D3-10. A record whose `src` is empty cannot be
// honoured without inventing where the file should go, and inventing is the failure mode of
// this whole sub-stage: the destination is the one thing --restore must not guess at.
func TestRestoreRefusesARecordWithNoSourcePath(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "no-src", stateTrashed, "", false)

	code, out, errOut := runFrom(t, s.x, "--restore", "no-src")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if want := "record has no source path (use --to)"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	// The hint is a sentence about a flag the user has not tried yet. Once they have, telling
	// them to write it again is noise: --to supplies the directory but no file name, and the
	// record still cannot say what to call the object.
	code, _, errOut = runFrom(t, s.x, "--restore", "--to="+s.root, "no-src")
	if code != exitFailure {
		t.Errorf("--to exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut, "record has no source path") || strings.Contains(errOut, "use --to") {
		t.Errorf("--to stderr = %q, want the reason without a flag the user already wrote", errOut)
	}
	if names := objectNames(t, s.uidDir); len(names) != 1 {
		t.Errorf("the basket holds %v, want the object untouched", names)
	}
}

// TestRestoreRefusesARelativeSourceIsD312: FR-41 stores an absolute path with its directory
// part resolved, so a relative one is damage. Resolving it against the working directory is
// the silent answer — the object would land wherever the command happened to be typed, which
// is the same class of mistake as reading $PWD for the basket (L-15) — so the refusal has to
// be loud even though a guess was available.
func TestRestoreRefusesARelativeSource(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "rel-src", stateTrashed, "sub/one.txt", false)

	code, _, errOut := runFrom(t, s.x, "--restore", "rel-src")
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if want := "recorded source is not an absolute path (use --to)"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	// Nothing was created under the working directory the guess would have used.
	if _, err := lstatPath(filepath.Join(s.x, "sub")); err == nil {
		t.Errorf("--restore resolved a relative source against %s and created %s", s.x, "sub")
	}
	if _, err := lstatPath(filepath.Join(s.root, "sub")); err == nil {
		t.Errorf("--restore resolved a relative source against the filesystem root")
	}
}

// TestRestoreWithToTakesOnlyTheNameFromARelativeSource is the useful half of D3-12: the
// directory is the user's, so the only fact still missing is the name, and the last component
// of a path is well defined without resolving anything. The point of the test is what is NOT
// consulted: the working directory.
func TestRestoreWithToTakesOnlyTheNameFromARelativeSource(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "rel-src", stateTrashed, "some/where/one.txt", false)
	dest := filepath.Join(s.root, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.root, "--restore", "--to="+dest, "rel-src")
	if code != exitOK {
		t.Fatalf("exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(filepath.Join(dest, "one.txt")); err != nil {
		t.Errorf("the object did not land in %s: %v", dest, err)
	}
	if _, err := lstatPath(filepath.Join(s.root, "some")); err == nil {
		t.Errorf("--restore created the intermediate directory of the relative source")
	}
}

// TestRestoreRefusesADotAsAnID is D3-13. The refusal belongs to the journal reader rather than
// to --restore, and the reason is the write: `.` and `..` are names of directories that exist,
// so a basket holding such a record would hand --restore an object that resolves to the
// basket's own directory or its parent.
func TestRestoreRefusesADotAsAnID(t *testing.T) {
	for _, id := range []string{".", ".."} {
		t.Run(id, func(t *testing.T) {
			s := newListScratch(t)
			damagedRecord(t, s, id, stateTrashed, filepath.Join(s.x, "one.txt"), true)

			code, _, errOut := runFrom(t, s.x, "--restore", id)
			if code != exitFailure {
				t.Errorf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
			}
			if !strings.Contains(errOut, "no such entry in the basket") {
				t.Errorf("stderr = %q, want the reader's refusal, so the id never reaches the write", errOut)
			}
			// The reader's refusal is a diagnostic about the journal rather than silence: a
			// record that cannot be a basket object is damage the next --list also reports.
			if !strings.Contains(errOut, "index") {
				t.Errorf("stderr = %q, want the malformed-record diagnostic from the journal reader", errOut)
			}
			// The basket's own directory is untouched, which is what the refusal protects.
			if names := objectNames(t, s.uidDir); len(names) != 0 {
				t.Errorf("the basket holds %v, want it empty", names)
			}
		})
	}
}

// TestRestoreRefusesAStagedRecordIsD314: a staged record says a move was journalled and did
// not complete. Whether the object moved is a fact about the basket that --fsck is written to
// settle; --restore answering it would be a guess expressed as a write.
func TestRestoreRefusesAStagedRecord(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "staged-one", stateStaged, filepath.Join(s.x, "one.txt"), false)

	code, _, errOut := runFrom(t, s.x, "--restore", "staged-one")
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if want := "operation did not complete (state staged), run --fsck"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if names := objectNames(t, s.uidDir); len(names) != 1 {
		t.Errorf("the basket holds %v, want the object where the run left it", names)
	}
	// The selector must not smuggle a staged record past the refusal: --all names it, and the
	// answer is the same reason with the same exit code.
	code, _, errOut = runFrom(t, s.root, "--restore", "--all")
	if code != exitFailure {
		t.Errorf("--all exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "state staged") {
		t.Errorf("--all stderr = %q, want the staged record reported, not skipped in silence", errOut)
	}
}

// TestRestoreRefusesAnErrorRecord is D3-14's other state: FR-42 says an error record records a
// move that did not happen, so the object never entered the basket and there is nothing here
// to bring back.
func TestRestoreRefusesAnErrorRecord(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "err-one", stateError, filepath.Join(s.x, "one.txt"), false)

	code, _, errOut := runFrom(t, s.x, "--restore", "err-one")
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if want := "the object was never moved (state error)"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	// --list shows the same record without the missing mark (L-16), because its absence from
	// the basket is the content of the record. The two modes must not describe one record with
	// two different stories, so the refusal says "never moved" rather than "not in the basket".
	_, listing, _ := runFrom(t, s.x, "--list", "--all")
	if !strings.Contains(listing, "err-one") {
		t.Errorf("--list does not show the error record the refusal is about:\n%s", listing)
	}
}

// TestRestoreRefusesARecordWithNoObject is the `missing` case of a live record: the journal is
// honest and the object is gone. The alternative — creating a file to match a sentence — is
// the one thing the mode may not do.
func TestRestoreRefusesARecordWithNoObject(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "gone-one", stateTrashed, filepath.Join(s.x, "one.txt"), true)

	code, _, errOut := runFrom(t, s.x, "--restore", "gone-one")
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if want := "the object is not in the basket"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err == nil {
		t.Errorf("--restore created %s out of a record with no object behind it", "one.txt")
	}
}

// TestRestoreRefusesAStateItDoesNotKnow is the same rule applied to a word this program never
// writes. --list calls such a record an orphan (L-3); a mode that writes must not take the
// word of a state it cannot name.
func TestRestoreRefusesAStateItDoesNotKnow(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "odd-state", "shiny", filepath.Join(s.x, "one.txt"), false)

	code, _, errOut := runFrom(t, s.x, "--restore", "odd-state")
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, `unknown state 'shiny'`) || !strings.Contains(errOut, "run --fsck") {
		t.Errorf("stderr = %q, want the unknown state named and --fsck pointed at", errOut)
	}
	if names := objectNames(t, s.uidDir); len(names) != 1 {
		t.Errorf("the basket holds %v, want the object untouched", names)
	}
}

// TestRestoreSelectorsSkipSettledRecords is L-21's rule on the write side: a record in a
// settled state is a true statement about an object that already left, so it is not a restore
// instruction even when an object of that name happens to be in the basket — which is exactly
// what an orphan is. Selecting it by source path or by --all must not move that object.
func TestRestoreSelectorsSkipSettledRecords(t *testing.T) {
	for _, state := range []string{stateRestored, statePurged} {
		t.Run(state, func(t *testing.T) {
			s := newListScratch(t)
			src := filepath.Join(s.x, "one.txt")
			damagedRecord(t, s, "settled-one", state, src, false)

			// By --path, which is the selector that could reach it by accident: the source path
			// in the settled record matches the directory the user is standing in. Nothing is
			// restored, and the answer is the reason rather than silence (D3-21): the journal
			// knows the path and says the object is already back.
			code, _, errOut := runFrom(t, s.x, "--restore", "--path="+s.x)
			if code != exitFailure {
				t.Errorf("--path exit = %d, want %d, stderr %q", code, exitFailure, errOut)
			}
			if !strings.Contains(errOut, "has already been restored") {
				t.Errorf("--path stderr = %q, want the reason the settled record was not restored", errOut)
			}
			if code, _, errOut := runFrom(t, s.root, "--restore", "--all"); code != exitOK {
				t.Errorf("--all exit = %d, stderr %q, want the settled record left alone", code, errOut)
			}
			// The object is still in the basket, unaccounted for, which is the state --list
			// reported before this run and reports after it.
			if names := objectNames(t, s.uidDir); len(names) != 1 {
				t.Errorf("the basket holds %v, want the orphan where --list said it was", names)
			}
			if _, err := lstatPath(src); err == nil {
				t.Errorf("a %s record put an object back at %s", state, src)
			}
		})
	}
}

// TestRestoreReportsABrokenJournalLineAndKeepsGoing is the same leniency the journal reader
// already answers --list with: one line that does not parse is reported and does not stop the
// run, so the objects the journal can still describe come back.
func TestRestoreReportsABrokenJournalLineAndKeepsGoing(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	// The damage: a line that is not JSON at all, appended after the record.
	journal := filepath.Join(s.uidDir, indexName)
	raw, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, append(raw, []byte("{not json\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.x, "--restore", id)
	if code != exitOK {
		t.Fatalf("exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err != nil {
		t.Errorf("the object was not restored despite a readable record: %v", err)
	}
	// The damage is reported rather than swallowed (the reader's rule from 3a), and the
	// report does not by itself make the run a failure: the object the user asked for came
	// back, and the broken line is a fact about the journal for --fsck, not a refused request.
	if !strings.Contains(errOut, "index") {
		t.Errorf("stderr = %q, want the unreadable journal line reported", errOut)
	}
}

// TestRestoreOnAnAbsentBasketDoesNotCreateOne is the read-only opener's promise (D3-17, and
// the reason openTrashDirsReadOnly is the entry point --restore uses): asking to restore from a
// directory that has no basket must not build one, because the basket is user data whose
// absence is itself the answer (NFR-4).
func TestRestoreOnAnAbsentBasketDoesNotCreateOne(t *testing.T) {
	s := newListScratch(t)
	// The fixture has never moved anything, so there is no basket at all.
	basket := filepath.Join(s.root, trashDirName)
	if _, err := lstatPath(basket); err == nil {
		t.Fatalf("%s exists before the run; the fixture must not create a basket", basket)
	}

	t.Run("an id", func(t *testing.T) {
		code, _, errOut := runFrom(t, s.x, "--restore", "whatever-id")
		if code != exitFailure {
			t.Errorf("exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
		}
		if !strings.Contains(errOut, "no such entry in the basket") {
			t.Errorf("stderr = %q, want the id answered as unknown", errOut)
		}
	})
	t.Run("all", func(t *testing.T) {
		// D3-17: a valid selection over nothing is not an error, but it is not silence
		// either — "nothing to restore" and "I did not understand you" must not sound alike.
		code, out, errOut := runFrom(t, s.x, "--restore", "--all")
		if code != exitOK {
			t.Errorf("exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty", out)
		}
		if !strings.Contains(errOut, "nothing to restore") {
			t.Errorf("stderr = %q, want the one-line answer about an empty basket", errOut)
		}
	})

	if _, err := lstatPath(basket); err == nil {
		t.Errorf("%s exists after the runs: --restore created a basket it was only asked to read", basket)
	}
}

// TestRestoreLeavesTheBasketUsableAfterAFailure is the shape of a run that failed halfway: two
// objects, one destination free and one occupied. The one that could be restored is restored,
// the other stays, and the journal ends up with exactly one new record — a run that appended a
// record for the failed object would make the next --list lie about an object still in the
// basket.
func TestRestoreLeavesTheBasketUsableAfterAFailure(t *testing.T) {
	s := newListScratch(t)
	free := filepath.Join(s.x, "free.txt")
	blocked := filepath.Join(s.x, "blocked.txt")
	writeFile(t, free)
	writeFile(t, blocked)
	moveTo(t, s.x, "free.txt", "blocked.txt")
	writeFile(t, blocked)
	blockedID := listIDFor(t, s.x, "blocked.txt")
	freeID := listIDFor(t, s.x, "free.txt")

	before := len(journalRecords(t, s.uidDir))
	code, _, errOut := runFrom(t, s.x, "--restore", blockedID, freeID)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}
	if _, err := lstatPath(free); err != nil {
		t.Errorf("%s was not restored although nothing was in its way: %v", "free.txt", err)
	}
	if _, err := lstatPath(blocked); err != nil {
		t.Fatalf("%s was moved although the destination was occupied: %v", "blocked.txt", err)
	}
	after := journalRecords(t, s.uidDir)
	if len(after) != before+1 {
		t.Errorf("the journal grew by %d records, want exactly the one for the object that came back",
			len(after)-before)
	}
	if after[len(after)-1].State != stateRestored || string(after[len(after)-1].ID) != freeID {
		t.Errorf("the new record is %q for %q, want %q for %q",
			after[len(after)-1].State, string(after[len(after)-1].ID), stateRestored, freeID)
	}
	// And the survivor is now the only thing the listing has to say about this directory.
	if n := listObjectLines(mustList(t, s.x)); n != 1 {
		t.Errorf("--list shows %d objects after the partial run, want the blocked one:\n%s",
			n, mustList(t, s.x))
	}
}

// TestRestoreDoesNotFollowASymlinkAtTheDestination is D3-2's last sentence: the target name is
// never opened, so a symlink in the way is an occupied destination rather than a door. Without
// NOREPLACE this is where a journal pointing at, say, /etc/passwd would become a write through
// a link the attacker placed there.
func TestRestoreDoesNotFollowASymlinkAtTheDestination(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "one.txt")
	writeFile(t, src)
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	victim := filepath.Join(s.root, "victim")
	if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, src); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runFrom(t, s.x, "--restore", id)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "destination exists (use -f)") {
		t.Errorf("stderr = %q, want the symlink answered as an occupied destination", errOut)
	}
	body, err := os.ReadFile(victim)
	if err != nil || string(body) != "keep me" {
		t.Errorf("the file behind the symlink changed: %q, %v", body, err)
	}
	link, err := os.Readlink(src)
	if err != nil || link != victim {
		t.Errorf("the symlink is no longer the symlink it was: %q, %v", link, err)
	}
}

// TestRestoreDoesNotTouchTheObjectMetadataFromTheRecord is L-22. The journal carries a `mode`
// and no mtime at all, so "apply the record" would mean chmod from a line of text and nothing
// about the modification time. The object is the authority: a rename returns the same inode,
// and the record's job is to describe the trashing.
func TestRestoreDoesNotTouchTheObjectMetadataFromTheRecord(t *testing.T) {
	s := newListScratch(t)
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	// The object is moved with the mode the record will agree with, then the mode is changed
	// inside the basket — the state a hand-edited journal or a chmod after the move produces.
	src := filepath.Join(s.x, "one.txt")
	writeFileNamed(t, src, 0o644, mtime)
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")
	if err := os.Chmod(filepath.Join(s.uidDir, id), 0o666); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runFrom(t, s.x, "--restore", id)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr %q", code, errOut)
	}
	got := stampPath(t, src)
	if got.mode != 0o666 {
		t.Errorf("the restored object has mode %v: --restore rewrote it from the record (0644)"+
			" instead of returning the inode the basket held", got.mode)
	}
	if !got.mtime.Equal(mtime) {
		t.Errorf("the restored object's mtime is %v, want the %v it was moved with", got.mtime, mtime)
	}
}

// TestRestoreOnABasketOfOrphansSaysNoLiveEntry is D3-29: the basket can hold a file whose record
// is settled — --list calls it an orphan and prints it — so "holds no objects" contradicted the
// line the user had just been shown. The exit code stays the one of an empty scope (0, D3-17).
func TestRestoreOnABasketOfOrphansSaysNoLiveEntry(t *testing.T) {
	s := newListScratch(t)
	damagedRecord(t, s, "settled", statePurged, filepath.Join(s.x, "settled.txt"), false)

	code, out, errOut := runFrom(t, s.x, "--restore", "--all")
	if code != exitOK || out != "" {
		t.Fatalf("exit = %d, stdout %q; want 0 and silence", code, out)
	}
	if want := "holds no live entry"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
}
