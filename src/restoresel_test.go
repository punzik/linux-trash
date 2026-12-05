package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// How --restore decides what to restore (FR-52, D3-16, D3-17, D3-20, D3-21): the ids, --all,
// --path, and what each of them answers when it names nothing. The cases are apart from the
// write itself, which lives in restore_test.go and restoredamage_test.go, because a selection
// bug shows up as the wrong set of objects moving — a fact about the command line rather than
// about the destination.

// TestRestoreRefusesAnEmptyOptionValue is D3-11. An empty value is an accident with a shell
// variable, and the two options that take a path both answer it before touching anything.
func TestRestoreRefusesAnEmptyOptionValue(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	for _, argv := range [][]string{
		{"--restore", "--path="},
		{"--restore", "--to="},
	} {
		code, out, errOut := runFrom(t, s.x, append(argv, id)...)
		if code != exitFailure {
			t.Errorf("run(%v) exit = %d, want %d", argv, code, exitFailure)
		}
		if out != "" {
			t.Errorf("run(%v) stdout = %q, want empty", argv, out)
		}
		if !strings.Contains(errOut, "requires an argument") {
			t.Errorf("run(%v) stderr = %q, want the refusal of an empty value", argv, errOut)
		}
	}
}

// TestRestoreWithoutASelectionIsFR52 checks the sentence of FR-52 and, in the second case,
// that the refusal is not a usage error: an id that is simply not there is answered as a
// record error, with one line rather than the try-help pair.
func TestRestoreWithoutASelectionIsFR52(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--restore")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	// FR-52 quotes the diagnostic line; the try-help after it is this program's standing
	// accompaniment to a command-line refusal, the same pair FR-7 prints for a missing operand
	// (main_test.go pins that one), and a refusal of a selection would be the odd one out
	// without it.
	if want := "trash: --restore requires an id, --path or --all\n" + tryHelp + "\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}

	// An empty operand names nothing. It is not the FR-52 case above — a selection was made,
	// it is just empty — and the answer is the one for an id the journal does not hold.
	code, _, errOut = runFrom(t, s.x, "--restore", "")
	if code != exitFailure {
		t.Errorf("empty operand exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "cannot restore ''") {
		t.Errorf("stderr = %q, want the empty id named in the record error", errOut)
	}

	// --restore= is the same accident written inside the option (FR-52's second spelling).
	// The empty value names no id, so what is left is the line above with no selection at all
	// rather than a directory option with an empty argument: the id of an object is matched
	// exactly, so an empty one cannot widen anything, and FR-52's sentence is the true answer.
	code, _, errOut = runFrom(t, s.x, "--restore=")
	if code != exitFailure {
		t.Errorf("--restore= exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}
	if want := "trash: --restore requires an id, --path or --all\n" + tryHelp + "\n"; errOut != want {
		t.Errorf("--restore= stderr = %q, want %q", errOut, want)
	}

	// One id given the other way, with `--restore=<id>`, must work: the option and the operand
	// are two spellings of the same selection (FR-52), so the id inside the option has to be
	// the id the mode acts on.
	if code, out, errOut := runFrom(t, s.x, "--restore="+listIDFor(t, s.x, "one.txt")); code != exitOK {
		t.Fatalf("--restore=<id> exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err != nil {
		t.Errorf("--restore=<id> did not restore the object: %v", err)
	}
}

// TestRestoreNamesEveryUnknownIDItWasGiven is D3-17's per-record rule applied to ids: the
// user who names three objects gets three answers, and the run's exit code is the failure of
// the whole, not of the first object alone.
func TestRestoreNamesEveryUnknownIDItWasGiven(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	real := listIDFor(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--restore", "no-such-id", real)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "cannot restore 'no-such-id': no such entry in the basket") {
		t.Errorf("stderr = %q, want the unknown id named", errOut)
	}
	// The id that did exist was restored anyway: one bad name in the list is not a reason to
	// leave the good object in the basket.
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err != nil {
		t.Errorf("%s was not restored after its neighbour failed: %v", "one.txt", err)
	}
}

// TestRestoreNamesAPathOperandAsTheWrongKindOfName is the confusion the two modes make
// possible: --list finds an object from a source-path operand (FR-50), so the same argument
// in front of --restore names nothing (FR-52 takes ids). The refusal has to say both that the
// id is unknown and what kind of name was expected — otherwise the user re-types the same
// argument and gets the same line.
func TestRestoreNamesAPathOperandAsTheWrongKindOfName(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "one.txt")
	writeFile(t, src)
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--restore", src)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "cannot restore '"+src+"': no such entry in the basket") {
		t.Errorf("stderr = %q, want the path named as an unknown id", errOut)
	}
	if !strings.Contains(errOut, "use --path") {
		t.Errorf("stderr = %q, want the pointer to the selector that takes a path", errOut)
	}
	// An id, which cannot contain a separator, gets the plain sentence: the hint is for the
	// case that could not have been an id, not for every unknown name.
	if code, _, errOut := runFrom(t, s.x, "--restore", "no-such-id"); code != exitFailure ||
		errOut != "trash: cannot restore 'no-such-id': no such entry in the basket\n" {
		t.Errorf("run exit = %d, stderr = %q, want the plain unknown-id line", code, errOut)
	}
}

// TestRestoreAllRestoresEveryLiveRecordIsD316: the selector is the union of what it names, and and
// the exit code is the union's result. Two directories and two filesystems' worth of
// directories are the point — the selection is the basket, not the working directory.
func TestRestoreAllRestoresEveryLiveRecord(t *testing.T) {
	s := newListScratch(t)
	for _, d := range []string{s.x, s.y} {
		writeFile(t, filepath.Join(d, "one.txt"))
		moveTo(t, d, "one.txt")
	}
	// One record that cannot be honoured: the run must still do the two that can, and still
	// answer with the failure code.
	blocked := filepath.Join(s.y, "blocked.txt")
	writeFile(t, blocked)
	moveTo(t, s.y, "blocked.txt")
	writeFile(t, blocked)

	code, out, errOut := runFrom(t, s.root, "--restore", "--all")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	for _, want := range []string{filepath.Join(s.x, "one.txt"), filepath.Join(s.y, "one.txt")} {
		if _, err := lstatPath(want); err != nil {
			t.Errorf("%s was not restored by --all: %v", want, err)
		}
	}
	if !strings.Contains(errOut, "destination exists (use -f)") {
		t.Errorf("stderr = %q, want the reason the blocked record failed", errOut)
	}
	// The object that could not be restored is where the user can still see it.
	if names := objectNames(t, s.uidDir); len(names) != 1 {
		t.Errorf("the basket holds %v, want only the blocked object", names)
	}
}

// TestRestorePathSelectsTheRecordsOfOneSourcePath is FR-52's --path selector: the objects
// trashed from one path, and only those.
func TestRestorePathSelectsTheRecordsOfOneSourcePath(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	writeFile(t, filepath.Join(s.x, "two.txt"))
	writeFile(t, filepath.Join(s.y, "three.txt"))
	moveTo(t, s.x, "one.txt", "two.txt")
	moveTo(t, s.y, "three.txt")

	code, out, errOut := runFrom(t, s.root, "--restore", "--path="+s.x)
	if code != exitOK {
		t.Fatalf("--restore --path exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, name := range []string{"one.txt", "two.txt"} {
		if _, err := lstatPath(filepath.Join(s.x, name)); err != nil {
			t.Errorf("%s was not restored: %v", name, err)
		}
	}
	if _, err := lstatPath(filepath.Join(s.y, "three.txt")); err == nil {
		t.Error("--path restored an object trashed from the other directory")
	}
	if n := listObjectLines(mustList(t, s.y)); n != 1 {
		t.Errorf("the other directory's object is gone from the basket: %s", mustList(t, s.y))
	}
}

// TestRestorePathNamesAPathItHasNoRecordsFor is D3-21: a --path that matches nothing is a
// failure of the same kind as an unknown id, because the line named something concrete. With
// the success path silent, exit 0 and no output would leave the user to find out by looking.
func TestRestorePathNamesAPathItHasNoRecordsFor(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	absent := filepath.Join(s.root, "never-trashed-from-here")
	code, out, errOut := runFrom(t, s.root, "--restore", "--path="+absent)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if want := "trash: no entry recorded from '" + absent + "'\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	// The object that is in the basket is untouched: an unmatched selector must not become a
	// request to restore everything.
	if n := listObjectLines(mustList(t, s.root)); n != 1 {
		t.Errorf("the basket holds %d objects after a selector that matched nothing:\n%s", n, mustList(t, s.root))
	}
}

// TestRestorePathSelectsOneFileAndNotItsNeighbours is the same selector at the other end of
// its range: naming one object must not bring back the directory it came from.
func TestRestorePathSelectsOneFileAndNotItsNeighbours(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	// The neighbour that matters: its path *begins* with the selector's, so a selector
	// compared as a prefix would bring it back too. `two.txt` only rules out the sloppier
	// "everything in the directory".
	writeFile(t, filepath.Join(s.x, "one.txt.bak"))
	writeFile(t, filepath.Join(s.x, "two.txt"))
	moveTo(t, s.x, "one.txt", "one.txt.bak", "two.txt")

	code, _, errOut := runFrom(t, s.root, "--restore", "--path="+filepath.Join(s.x, "one.txt"))
	if code != exitOK {
		t.Fatalf("exit = %d, stderr %q", code, errOut)
	}
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err != nil {
		t.Errorf("one.txt was not restored: %v", err)
	}
	for _, name := range []string{"one.txt.bak", "two.txt"} {
		if _, err := lstatPath(filepath.Join(s.x, name)); err == nil {
			t.Errorf("%s came back, and the selector named only its neighbour", name)
		}
	}
}

// TestRestoreSucceedsInSilenceIsD318: success writes nothing. The tests above compare stderr
// with an exact string, and this one says why that is the right shape — rm says nothing, and
// the object appearing at its path is the report.
func TestRestoreSucceedsInSilenceIsD318(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "quiet.txt")
	writeFile(t, src)
	moveTo(t, s.x, "quiet.txt")
	id := listIDFor(t, s.x, "quiet.txt")

	for _, argv := range [][]string{{"--restore", id}, {"--restore", "--all"}, {"--restore", "--path=" + s.x}} {
		code, out, errOut := runFrom(t, s.x, argv...)
		if code != exitOK {
			t.Errorf("run(%v) exit = %d, stderr %q", argv, code, errOut)
		}
		if out != "" || errOut != "" {
			t.Errorf("run(%v) wrote stdout %q stderr %q, want silence", argv, out, errOut)
		}
		writeFile(t, src)
		moveTo(t, s.x, "quiet.txt")
		id = listIDFor(t, s.x, "quiet.txt")
	}
}

// TestRestoreRejectsTheVerbosityOptionIsD318sOtherHalf: there is no mode of --restore that
// prints a success line, so the option that would ask for one is refused rather than ignored.
func TestRestoreRejectsTheVerbosityOption(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	code, _, errOut := runFrom(t, s.x, "--restore", "-v", id)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut, "-v") {
		t.Errorf("stderr = %q, want the conflict to name the option it refuses", errOut)
	}
}

// TestRestoreOfASymlinkReturnsASymlink is the round trip for the object type a copy could not
// survive: a link whose target does not exist comes back as the same link, not as an error
// about a target that was never there.
func TestRestoreOfASymlinkReturnsASymlink(t *testing.T) {
	s := newListScratch(t)
	link := filepath.Join(s.x, "link")
	if err := os.Symlink("nowhere-at-all", link); err != nil {
		t.Fatal(err)
	}
	moveTo(t, s.x, "link")

	id := listIDFor(t, s.x, "link")
	if code, out, errOut := runFrom(t, s.x, "--restore", id); code != exitOK {
		t.Fatalf("--restore exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("the restored object is not a symlink: %v", err)
	}
	if target != "nowhere-at-all" {
		t.Errorf("the link points at %q, want %q", target, "nowhere-at-all")
	}
}

// TestRestoreRoundTripPreservesBytesInTheName is the NFR-2 promise on the way out of the
// basket. The name is built from bytes that are not valid UTF-8, and the comparison is with
// the bytes rather than with the rendered listing.
func TestRestoreRoundTripPreservesBytesInTheName(t *testing.T) {
	s := newListScratch(t)
	raw := "bad\xff\xfename"
	src := filepath.Join(s.x, raw)
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	moveTo(t, s.x, raw)

	id := listIDFor(t, s.x, raw)
	if code, out, errOut := runFrom(t, s.x, "--restore", id); code != exitOK {
		t.Fatalf("--restore exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	entries, err := os.ReadDir(s.x)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("%s holds %d entries, want the one restored name", s.x, len(entries))
	}
	if entries[0].Name() != raw {
		t.Errorf("the restored name is %q, want the bytes %q", entries[0].Name(), raw)
	}
}

// TestRefreshSelectionJudgesTheJournalUnderTheLock is D3-22, tested where the rule lives. The
// race itself cannot be staged from one process — the window is between taking the lock and
// reading the file — so what is pinned here is the contract the loop depends on: after the
// re-read under the lock, an item carries what the journal says now, and an id the journal no
// longer comes back as an item at all.
//
// The scenario the rule exists for is the one the move guards against under the same lock
// (FR-32's collision retry): a parallel command restored the object, freeing the name, and a
// second trashing of a same-named file in the same second took the name back. A restore that
// went on remembering the record it read before the lock would move that unrelated object to
// the path of the first one and journal it as restored.
func TestRefreshSelectionJudgesTheJournalUnderTheLock(t *testing.T) {
	stale := []restoreItem{
		{rec: indexRecord{ID: byteString("a.txt"), Src: byteString("/work/a.txt"), State: stateTrashed}, present: true},
		{rec: indexRecord{ID: byteString("b.txt"), Src: byteString("/work/b.txt"), State: stateTrashed}, present: true},
	}
	// Under the lock: `a.txt` has been restored by someone else and the name is taken again by
	// a new object; `b.txt` is no longer in the journal at all.
	live := map[string]indexRecord{
		"a.txt": {ID: byteString("a.txt"), Src: byteString("/work/a.txt"), State: stateRestored},
	}
	present := map[string]bool{"a.txt": true}

	items, lost := refreshSelection(stale, live, present)
	if len(lost) != 1 || lost[0] != "b.txt" {
		t.Errorf("lost = %v, want the one id the journal no longer holds", lost)
	}
	if len(items) != 1 {
		t.Fatalf("%d items after the re-read, want 1: %v", len(items), items)
	}
	if got := items[0].rec.State; got != stateRestored {
		t.Errorf("state after the re-read = %q, want %q", got, stateRestored)
	}
	// The point of handing over the fresh record: the write side's own gate is then what
	// refuses, so the object that now answers to the name is not touched.
	if err := restorableState(items[0]); err == nil {
		t.Error("the refreshed record was accepted by the state gate, want a refusal")
	} else if want := "already restored"; !strings.Contains(err.Error(), want) {
		t.Errorf("refusal = %q, want it to say %q", err, want)
	}
}

// TestRefreshSelectionKeepsTheObjectThatWentAway is the same re-read on the other axis: the
// journal still says trashed, but the object has left the basket. Presence comes from the fresh
// listing, so the record is refused as the missing object it is now rather than renamed.
func TestRefreshSelectionKeepsTheObjectThatWentAway(t *testing.T) {
	stale := []restoreItem{
		{rec: indexRecord{ID: byteString("c.txt"), Src: byteString("/work/c.txt"), State: stateTrashed}, present: true},
	}
	live := map[string]indexRecord{"c.txt": stale[0].rec}

	items, lost := refreshSelection(stale, live, map[string]bool{})
	if len(lost) != 0 {
		t.Fatalf("lost = %v, want none: the record is still there", lost)
	}
	if len(items) != 1 || items[0].present {
		t.Fatalf("items = %v, want one item the fresh listing calls absent", items)
	}
	if err := restorableState(items[0]); err == nil {
		t.Error("an absent object was accepted, want a refusal")
	} else if want := "not in the basket"; !strings.Contains(err.Error(), want) {
		t.Errorf("refusal = %q, want it to say %q", err, want)
	}
}
