package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AC-21 (FR-55, FR-54): taking objects out of the basket for good.
//
// The fixture rule of 3a and 3b holds here more than anywhere, because this is the mode that
// removes: the basket and the journal are built by *moving* things with the program, so a
// purge is tested against the writer's idea of the journal rather than against one invented
// here. The hand-written journal is the damage cases and they are in purgedamage_test.go.
//
// What the file is for, in one sentence: --purge removes what it was told to remove and
// nothing else. TestPurgeTouchesNothingThatWasNotNamed is the test that says so, and it is the
// one to read first (NFR-4, AC-24).

// purgeFrom runs one invocation from dir with stdin fed to the program, which is what the
// question of D3-3 reads. runFrom cannot do it: it drives runOnce, which answers every question
// with an empty stdin, and an empty stdin is exactly the case AC-21 pins as a refusal.
func purgeFrom(t *testing.T, dir, stdin string, argv ...string) (int, string, string) {
	t.Helper()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prev); err != nil {
			t.Fatalf("restore the working directory to %s: %v", prev, err)
		}
	})
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
	var out, errOut bytes.Buffer
	code := run(argv, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// TestAC21PurgeRemovesTheNamedObjectAndClosesTheRecord is AC-21's first sentence and the round
// trip the mode is about: the object is gone from the basket, the record says purged, and the
// history of the object survives the way a restore's does.
func TestAC21PurgeRemovesTheNamedObjectAndClosesTheRecord(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "notes.txt"))
	moveTo(t, s.x, "notes.txt")
	id := listIDFor(t, s.x, "notes.txt")

	code, out, errOut := purgeFrom(t, s.x, "", "--purge", id, "-f")
	if code != exitOK || out != "" || errOut != "" {
		t.Fatalf("--purge exit = %d, stdout %q, stderr %q; want 0 and silence", code, out, errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 0 {
		t.Errorf("the basket still holds %v after the purge", names)
	}
	rec := lastRecord(t, s.uidDir, id)
	if rec.State != statePurged {
		t.Errorf("the last record for %s is %q, want %q", id, rec.State, statePurged)
	}
	// The record that closes a purge keeps the source the object was trashed from, the same
	// rule FR-52's record follows: the journal is the history of the object, not an index of
	// where things are now.
	if string(rec.Src) != filepath.Join(s.x, "notes.txt") {
		t.Errorf("the purged record says src %q, want %q", string(rec.Src), filepath.Join(s.x, "notes.txt"))
	}
	if _, err := time.Parse(time.RFC3339, rec.UTC); err != nil {
		t.Errorf("the purged record has an unparsable stamp %q: %v", rec.UTC, err)
	}
	trashed := 0
	for _, r := range journalRecords(t, s.uidDir) {
		if string(r.ID) == id && r.State == stateTrashed {
			trashed++
		}
	}
	if trashed != 1 {
		t.Errorf("the journal holds %d trashed records for %s, want 1: closing a record does not "+
			"remove the record it closed", trashed, id)
	}
	if n := listObjectLines(mustList(t, s.x)); n != 0 {
		t.Errorf("--list shows %d objects after the purge, want 0", n)
	}
}

// TestAC21PurgeWithoutConfirmationOnNonTTYRefuses is D3-23 and AC-21's clause about a run with
// nobody to ask: exit 1, and the files intact. The second half is the same run with -f, which
// is the answer "yes" written on the command line and needs no terminal.
func TestAC21PurgeWithoutConfirmationOnNonTTYRefuses(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "notes.txt"))
	moveTo(t, s.x, "notes.txt")
	id := listIDFor(t, s.x, "notes.txt")

	code, out, errOut := purgeFrom(t, s.x, "", "--purge", id)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if want := "refusing to purge"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 {
		t.Errorf("the basket holds %v after a refused purge, want the object left alone", names)
	}
	if rec := lastRecord(t, s.uidDir, id); rec.State != stateTrashed {
		t.Errorf("the record is %q after a refused purge, want %q", rec.State, stateTrashed)
	}

	// -f needs no terminal, and it is the whole difference: the same run, the same object.
	code, _, errOut = purgeFrom(t, s.x, "", "--purge", id, "-f")
	if code != exitOK {
		t.Errorf("exit with -f = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 0 {
		t.Errorf("the basket holds %v after a purge with -f, want it empty", names)
	}
}

// TestAC21PurgeAsksOnceForTheWholeSelection is D3-3: one question for the selection, with the
// count and the size, and an answer of "no" leaves everything where it is. The wording is pinned
// byte for byte the way every other question of the program is, because the count and the size
// are the whole content of the answer a person gives.
func TestAC21PurgeAsksOnceForTheWholeSelection(t *testing.T) {
	s := newListScratch(t)
	for _, name := range []string{"one.txt", "two.txt"} {
		writeFile(t, filepath.Join(s.x, name))
	}
	moveTo(t, s.x, "one.txt", "two.txt")

	code, out, errOut := purgeFrom(t, s.x, "n\n", "--purge", "--all", "---presume-input-tty")
	if code != exitOK {
		t.Errorf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if n := strings.Count(errOut, "? "); n != 1 {
		t.Errorf("stderr = %q, want exactly one question", errOut)
	}
	if want := "trash: purge 2 objects, 2 bytes? "; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 2 {
		t.Errorf("the basket holds %v after a declined purge, want both objects", names)
	}

	// The same run answered "yes" removes both, and asks the same one question.
	code, _, errOut = purgeFrom(t, s.x, "y\n", "--purge", "--all", "---presume-input-tty")
	if code != exitOK {
		t.Errorf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if n := strings.Count(errOut, "? "); n != 1 {
		t.Errorf("stderr = %q, want exactly one question", errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 0 {
		t.Errorf("the basket holds %v after an accepted purge, want it empty", names)
	}
}

// TestAC21PurgeWithForceAsksNothing is the other half of rev.30's AC-21: -f silences the
// question even where a terminal could be answered, because the flag is the answer.
func TestAC21PurgeWithForceAsksNothing(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, _, errOut := purgeFrom(t, s.x, "y\n", "--purge", "--all", "-f", "---presume-input-tty")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if strings.Contains(errOut, "? ") {
		t.Errorf("stderr = %q, want no question under -f", errOut)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want empty", errOut)
	}
}

// TestPurgeTouchesNothingThatWasNotNamed is the NFR-4 test of this sub-stage: a basket that
// holds more than the selection comes out of the purge with the rest of it exactly as it was —
// the names, the bytes, the modes and the records. A purge that widened to the whole basket
// would satisfy every other test in this file, which is why this one exists.
func TestPurgeTouchesNothingThatWasNotNamed(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "named.txt"))
	writeFile(t, filepath.Join(s.x, "keep1.txt"))
	writeFile(t, filepath.Join(s.y, "keep2.txt"))
	if err := os.MkdirAll(filepath.Join(s.x, "tree", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.x, "tree", "inner.txt"))
	moveTo(t, s.x, "named.txt", "keep1.txt", "tree")
	moveTo(t, s.y, "keep2.txt")

	ids := map[string]string{}
	for _, op := range []struct{ dir, name string }{
		{s.x, "named.txt"}, {s.x, "keep1.txt"}, {s.y, "keep2.txt"}, {s.x, "tree"},
	} {
		ids[op.name] = listIDFor(t, op.dir, op.name)
	}
	// The stamps of everything that is not the object being purged, taken by id: the basket
	// holds ids, and a test that compared source names would be comparing nothing.
	stamps := map[string]fileStamp{}
	for _, name := range []string{"keep1.txt", "keep2.txt"} {
		stamps[name] = stampPath(t, filepath.Join(s.uidDir, ids[name]))
	}

	code, _, errOut := purgeFrom(t, s.x, "", "--purge", ids["named.txt"], "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}

	after := sortedNames(objectNames(t, s.uidDir))
	// The basket holds ids and an id carries the second the object was moved, so sorting
	// sorts by that moment and not by name: a want-list written in name order matches only
	// while every move lands in the same second. `gate.sh test2` (-count=2) caught exactly
	// that — the first run passed, the second failed on a tick between two moves. Sort the
	// want-list by the same key: two sorted lists are equal exactly when the sets are equal,
	// and the set is what this test is about.
	want := sortedNames([]string{ids["keep1.txt"], ids["keep2.txt"], ids["tree"]})
	if strings.Join(after, ",") != strings.Join(want, ",") {
		t.Errorf("the basket holds %v after purging one id, want the other three objects %v", after, want)
	}
	for _, name := range []string{"keep1.txt", "keep2.txt"} {
		if got := stampPath(t, filepath.Join(s.uidDir, ids[name])); got != stamps[name] {
			t.Errorf("%s is %+v after the purge, the object that was moved was %+v", name, got, stamps[name])
		}
	}
	// The tree is still there, whole: a purge of one object must not walk into another one's
	// contents, which is the failure a recursive removal invites.
	if _, err := os.Stat(filepath.Join(s.uidDir, ids["tree"], "inner.txt")); err != nil {
		t.Errorf("the untouched tree lost a file: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(s.uidDir, ids["tree"], "sub")); err != nil || !fi.IsDir() {
		t.Errorf("the untouched tree lost its empty directory: %v", err)
	}
	// And their records are untouched: the last record of every other object still says the
	// object is in the basket.
	for _, name := range []string{"keep1.txt", "keep2.txt", "tree"} {
		if rec := lastRecord(t, s.uidDir, ids[name]); rec.State != stateTrashed {
			t.Errorf("the record of %s is %q after a purge of another object, want %q",
				name, rec.State, stateTrashed)
		}
	}
	// The listing still shows what it showed before, minus the one object that was named: the
	// purged record is no longer an object, and the three that were not named are.
	if n := listObjectLines(mustList(t, s.x)); n != 3 {
		t.Errorf("--list --all shows %d objects after purging one of four, want 3", n)
	}
}

// TestPurgeOfADirectoryRemovesTheWholeTree is D3-27: a directory `-r` moved in with one rename
// is one object, and unlinkat with flags 0 answers EISDIR on it, so the tree is taken apart
// bottom-up. The assertion is that nothing is left of it — a walk that removed the files and
// not the directories would pass a test that only counted names.
func TestPurgeOfADirectoryRemovesTheWholeTree(t *testing.T) {
	s := newListScratch(t)
	if err := os.MkdirAll(filepath.Join(s.x, "tree", "sub", "deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.x, "tree", "a.txt"))
	writeFile(t, filepath.Join(s.x, "tree", "sub", "b.txt"))
	writeFile(t, filepath.Join(s.x, "tree", "sub", "deeper", "c.txt"))
	moveTo(t, s.x, "tree")
	id := listIDFor(t, s.x, "tree")

	code, _, errOut := purgeFrom(t, s.x, "", "--purge", id, "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 0 {
		t.Errorf("the basket holds %v after purging a tree, want it empty", names)
	}
	if _, err := os.Stat(filepath.Join(s.uidDir, id)); !os.IsNotExist(err) {
		t.Errorf("the tree is still in the basket: %v", err)
	}
	if rec := lastRecord(t, s.uidDir, id); rec.State != statePurged {
		t.Errorf("the record of the tree is %q, want %q", rec.State, statePurged)
	}
}

// TestPurgeOfAnUnknownIDIsAnErrorPerRecord is the FR-55 answer to an operand the journal does
// not hold: one line naming the id, the rest of the run still done, and exit 1 because not
// everything asked for was done.
func TestPurgeOfAnUnknownIDIsAnErrorPerRecord(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "real.txt"))
	moveTo(t, s.x, "real.txt")
	real := listIDFor(t, s.x, "real.txt")

	code, _, errOut := purgeFrom(t, s.x, "", "--purge", "no-such-object", "-f")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if want := "no such entry in the basket"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if !strings.Contains(errOut, quoteName("no-such-object")) {
		t.Errorf("stderr = %q, want it to name the id", errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 {
		t.Errorf("the basket holds %v, want the real object untouched", names)
	}

	// A path instead of an id is the mistake --list invites, and the hint is for it.
	code, _, errOut = purgeFrom(t, s.x, "", "--purge", filepath.Join(s.x, "real.txt"), "-f")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if want := "use --list to find them"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want the hint %q", errOut, want)
	}

	// One bad id among good ones: the good one is still purged, and the run says what failed.
	code, _, errOut = purgeFrom(t, s.x, "", "--purge", real, "no-such-object", "-f")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d; stderr %q", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, quoteName("no-such-object")) {
		t.Errorf("stderr = %q, want it to name the bad id", errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 0 {
		t.Errorf("the basket holds %v, want the named object purged", names)
	}
}

// TestPurgeNeedsASelector is FR-55's own sentence for a line that named nothing: a usage error
// with the try-help line, because the answer is about how to write the command rather than
// about an object.
func TestPurgeNeedsASelector(t *testing.T) {
	code, out, errOut := runOnce(t, "--purge")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	want := "trash: --purge requires an id, --all or --older-than\n" + tryHelp + "\n"
	if errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

// TestPurgeOfAnAbsentBasketIsNotAnError is the read-only entry point doing its job: --purge must
// not create the basket it was asked to empty, and an empty scope is a complete answer rather
// than a syntax problem (D3-17, the rule --restore follows).
func TestPurgeOfAnAbsentBasketIsNotAnError(t *testing.T) {
	s := newListScratch(t)
	code, out, errOut := purgeFrom(t, s.x, "", "--purge", "--all", "-f")
	if code != exitOK || out != "" {
		t.Fatalf("exit = %d, stdout %q; want 0 and silence", code, out)
	}
	if want := "nothing to purge"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if _, err := os.Stat(filepath.Join(s.root, trashDirName, "1000")); err == nil {
		t.Error("--purge created a basket that did not exist")
	}
}

// TestPurgeAllOnAnEmptyBasketSaysSo is the same rule one step further: the basket exists and
// holds nothing, and the run says so rather than exiting in silence that could be read as a
// refusal or as a success over objects that were never there.
func TestPurgeAllOnAnEmptyBasketSaysSo(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")
	if code, _, errOut := purgeFrom(t, s.x, "", "--purge", id, "-f"); code != exitOK {
		t.Fatalf("the setup purge failed: %s", errOut)
	}

	code, out, errOut := purgeFrom(t, s.x, "", "--purge", "--all", "-f")
	if code != exitOK || out != "" {
		t.Fatalf("exit = %d, stdout %q; want 0 and silence", code, out)
	}
	if want := "holds no live entry"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
}

// TestParseOlderThanReadsTheThreeUnits is FR-55's value grammar and X-25's strictness applied
// to it: three units, the whole value written out, and anything else refused rather than read
// as a duration of zero — a filter that silently selected everything is the one answer a user
// did not ask for.
func TestParseOlderThanReadsTheThreeUnits(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"1d", 24 * time.Hour, true},
		{"12h", 12 * time.Hour, true},
		{"30m", 30 * time.Minute, true},
		{"0d", 0, true},
		{"365d", 365 * 24 * time.Hour, true},
		{"", 0, false},
		{"d", 0, false},
		{"1", 0, false},
		{"1x", 0, false},
		{"1D", 0, false}, // X-25: no case, no abbreviation
		{"-1d", 0, false},
		{"1dd", 0, false},
		{"1.5d", 0, false},
		{" 1d", 0, false},
		{"99999999999999999999d", 0, false}, // does not fit a Duration
	} {
		got, ok := parseOlderThan(tc.value)
		if ok != tc.ok {
			t.Errorf("parseOlderThan(%q) ok = %v, want %v", tc.value, ok, tc.ok)
			continue
		}
		if ok && got != tc.want {
			t.Errorf("parseOlderThan(%q) = %v, want %v", tc.value, got, tc.want)
		}
	}
}

// TestOlderThanRefusesAValueItCannotRead is the X-25 half: the value is checked before anything
// is opened, so a broken filter cannot turn into a deletion of everything.
func TestOlderThanRefusesAValueItCannotRead(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := purgeFrom(t, s.x, "", "--purge", "--all", "--older-than=1x", "-f")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if want := "invalid argument '1x' for '--older-than'"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 {
		t.Errorf("the basket holds %v, want the object untouched by a refused filter", names)
	}

	// An empty value is a value: `--older-than=` would select everything while looking like a
	// filter, and the program refuses an empty value the way it refuses --state= (D3-11).
	code, _, errOut = purgeFrom(t, s.x, "", "--purge", "--all", "--older-than=", "-f")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if want := "requires an argument"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
}

// TestAC21PurgeOlderThanTakesOnlyWhatIsOld is FR-55's selector and D3-26's rule about what
// `utc` means: the age is the time of the trashing, not the modification time of the object, and
// an object trashed a moment ago is not older than a day however old its bytes are.
func TestAC21PurgeOlderThanTakesOnlyWhatIsOld(t *testing.T) {
	s := newListScratch(t)
	real := trashTime
	t.Cleanup(func() { trashTime = real })

	// The first object is moved with the clock a month back, so its record says a month ago.
	trashTime = func() time.Time { return time.Now().UTC().Add(-720 * time.Hour) }
	writeFile(t, filepath.Join(s.x, "old.txt"))
	moveTo(t, s.x, "old.txt")
	oldID := listIDFor(t, s.x, "old.txt")

	// The second one is moved now, and its content is a month old — the modification time is
	// not what --older-than judges, and a filter that read mtime would take this object too.
	trashTime = real
	writeFile(t, filepath.Join(s.x, "new.txt"))
	moveTo(t, s.x, "new.txt")
	newID := listIDFor(t, s.x, "new.txt")

	code, _, errOut := purgeFrom(t, s.x, "", "--purge", "--older-than=1d", "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if names := sortedNames(objectNames(t, s.uidDir)); len(names) != 1 || names[0] != newID {
		t.Errorf("the basket holds %v, want only %s", names, newID)
	}
	if rec := lastRecord(t, s.uidDir, oldID); rec.State != statePurged {
		t.Errorf("the old record is %q, want %q", rec.State, statePurged)
	}
	if rec := lastRecord(t, s.uidDir, newID); rec.State != stateTrashed {
		t.Errorf("the new record is %q, want %q", rec.State, stateTrashed)
	}

	// A filter that names nothing says which filter, not that the basket is empty (D3-29).
	code, _, errOut = purgeFrom(t, s.x, "", "--purge", "--older-than=3650d", "-f")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, exitOK, errOut)
	}
	if want := "no entry older than 3650d"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
}
