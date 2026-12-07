package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// AC-20 (FR-52, FR-53, FR-54): bringing an object back out of the basket.
//
// The fixture rule of 3a holds here and matters more: the basket and the journal are built
// by *moving* things with the program, so a restore is tested against the writer's idea of
// the journal rather than against an idea invented in the test. Tests that write the journal
// by hand are the damage cases, and they are in restoredamage_test.go.
//
// The scratch is its own filesystem root for the same reason as in 3a: `.trash` is user data
// (NFR-4) and a test must not be able to point at a real basket.

// restoreScratch is the scratch of 3a with the two helpers 3b adds: the object's own
// metadata before the move, and the journal read back after the restore.

// fileStamp is what a test compares a restored object against: the facts about the object
// that AC-20 promises come back unchanged. mtime is the interesting one, because nothing in
// the journal records it (FR-41 stores `utc`, the time of the trashing) — the only way to
// restore it is not to touch it.
type fileStamp struct {
	mode  os.FileMode
	mtime time.Time
	size  int64
}

func stampPath(t *testing.T, path string) fileStamp {
	t.Helper()
	st, err := lstatPath(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return fileStamp{mode: os.FileMode(st.Mode) & 0o7777, mtime: mtimeOf(st), size: st.Size}
}

func mtimeOf(st syscall.Stat_t) time.Time {
	ts := st.Mtim
	return time.Unix(ts.Sec, ts.Nsec)
}

// writeFileNamed writes one file with the mode and the modification time the test asks for.
// The mode is set explicitly because umask would otherwise eat the bits the test is checking,
// and the time is set to a fixed instant in the past so a restore that stamped "now" would
// be visible rather than plausible.
func writeFileNamed(t *testing.T, path string, mode os.FileMode, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("payload"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// journalRecords reads the journal back the way a test needs it: every line, oldest first.
// It parses with the product's own record type, so a test cannot pass against a journal the
// product's reader would not accept.
func journalRecords(t *testing.T, uidDir string) []indexRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(uidDir, indexName))
	if err != nil {
		t.Fatalf("read the journal: %v", err)
	}
	var recs []indexRecord
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		var rec indexRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("journal line %q does not parse: %v", line, err)
		}
		recs = append(recs, rec)
	}
	return recs
}

// lastRecord returns the newest record for one id, which is the state the journal claims the
// object is in.
func lastRecord(t *testing.T, uidDir, id string) indexRecord {
	t.Helper()
	var found indexRecord
	for _, rec := range journalRecords(t, uidDir) {
		if string(rec.ID) == id {
			found = rec
		}
	}
	if found.ID == "" {
		t.Fatalf("the journal holds no record for %q", id)
	}
	return found
}

// objectNames lists the basket directory the way the next --list will: names only, minus the
// journal, which is a file of the basket rather than an object in it.
func objectNames(t *testing.T, uidDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(uidDir)
	if err != nil {
		t.Fatalf("read the basket %s: %v", uidDir, err)
	}
	var names []string
	for _, e := range entries {
		if e.Name() != indexName {
			names = append(names, e.Name())
		}
	}
	return names
}

// TestAC20RestoreReturnsTheObjectToItsPlace is AC-20's first sentence, and the round trip
// the whole sub-stage is about. The assertions are the three things the sentence names: the
// place, the metadata, and the record.
func TestAC20RestoreReturnsTheObjectToItsPlace(t *testing.T) {
	s := newListScratch(t)
	mtime := time.Date(2019, 3, 4, 5, 6, 7, 0, time.UTC)
	src := filepath.Join(s.x, "notes.txt")
	writeFileNamed(t, src, 0o640, mtime)
	before := stampPath(t, src)
	moveTo(t, s.x, "notes.txt")
	if _, err := lstatPath(src); err == nil {
		t.Fatal("the move left the object at its source")
	}

	id := listIDFor(t, s.x, "notes.txt")
	code, out, errOut := runFrom(t, s.x, "--restore="+id)
	if code != exitOK || out != "" || errOut != "" {
		t.Fatalf("--restore exit = %d, stdout %q, stderr %q", code, out, errOut)
	}

	after := stampPath(t, src)
	if after != before {
		t.Errorf("restored object is %+v, the object that was moved was %+v", after, before)
	}
	// The content, because a round trip that returns the right name and size but not the
	// bytes is the failure a user would never forgive.
	body, err := os.ReadFile(src)
	if err != nil || string(body) != "payload" {
		t.Errorf("restored content = %q, %v; want %q", body, err, "payload")
	}

	rec := lastRecord(t, s.uidDir, id)
	if rec.State != stateRestored {
		t.Errorf("the last record for %s is %q, want %q", id, rec.State, stateRestored)
	}
	// §3b and AC-20: the record that closes a restore keeps the source the object was
	// trashed from. The journal is the history of the object, not an index of where things
	// are now, and --list would show a rewritten source as the origin of an object that no
	// longer exists at that path.
	if string(rec.Src) != src {
		t.Errorf("the restored record says src %q, want %q", string(rec.Src), src)
	}
	// The stamp is the time of this operation rather than the one copied from the trashed
	// record: FR-41's one-utc rule pairs a staged/committed pair, and a restore is a
	// different operation with its own moment. Only the shape is assertable here — the two
	// records can legitimately share a second.
	if _, err := time.Parse(time.RFC3339, rec.UTC); err != nil {
		t.Errorf("the restored record has an unparsable stamp %q: %v", rec.UTC, err)
	}
	// The history survives: closing a record does not remove the record it closed.
	trashed := 0
	for _, r := range journalRecords(t, s.uidDir) {
		if string(r.ID) == id && r.State == stateTrashed {
			trashed++
		}
	}
	if trashed == 0 {
		t.Errorf("the journal no longer holds the trashed record for %s", id)
	}

	// The object is out of the basket, and the basket knows it.
	if names := objectNames(t, s.uidDir); len(names) != 0 {
		t.Errorf("the basket still holds %v after the restore", names)
	}
	if n := listObjectLines(mustList(t, s.x)); n != 0 {
		t.Errorf("--list shows %d objects after the restore, want 0:\n%s", n, mustList(t, s.x))
	}
}

// mustList runs --list and fails the test on any error, so the assertions below stay about
// what the listing contains.
func mustList(t *testing.T, dir string) string {
	t.Helper()
	code, out, errOut := runFrom(t, dir, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list exit = %d, stderr %q", code, errOut)
	}
	return out
}

// TestAC20RestoreOfADirectoryIsTheWholeTree checks that the round trip is a move rather than
// a walk: a directory comes back with everything inside it, which is what the rename gives
// and what a copy-based restore would have to get right one file at a time.
func TestAC20RestoreOfADirectoryIsTheWholeTree(t *testing.T) {
	s := newListScratch(t)
	dir := filepath.Join(s.x, "project")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "a.txt"))
	writeFile(t, filepath.Join(dir, "sub", "b.txt"))
	moveTo(t, s.x, "project")

	id := listIDFor(t, s.x, "project")
	if code, out, errOut := runFrom(t, s.x, "--restore="+id); code != exitOK {
		t.Fatalf("--restore exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, want := range []string{"a.txt", filepath.Join("sub", "b.txt")} {
		if _, err := lstatPath(filepath.Join(dir, want)); err != nil {
			t.Errorf("after the restore %s is missing under %s: %v", want, dir, err)
		}
	}
}

// TestAC20RestoreUnderAFreeName is AC-20's third clause: with -f and the original path taken,
// the object comes back next to what is in the way. The untouched neighbour is the assertion
// that matters — the mode of a restore that overwrote it would also exit 0.
func TestAC20RestoreUnderAFreeName(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "log.txt")
	writeFile(t, src)
	moveTo(t, s.x, "log.txt")
	// The user makes a new file at the same path between the move and the restore.
	writeFileNamed(t, src, 0o600, time.Unix(1000, 0))
	other := stampPath(t, src)

	id := listIDFor(t, s.x, "log.txt")
	// The object's metadata is read while it is still in the basket: after the restore the
	// only copy of it is the file this test is comparing against, and a bug that changed the
	// metadata on the way out would otherwise be compared with itself.
	inBasket := stampOf(t, id, s)
	code, out, errOut := runFrom(t, s.x, "-f", "--restore="+id)
	if code != exitOK {
		t.Fatalf("--restore -f exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	// FR-53 spells the free name <basename>.restored-<N>; AC-20 names the first of them.
	free := src + ".restored-1"
	if got := stampPath(t, free); got != inBasket {
		t.Errorf("the restored object at %s is %+v, the basket held %+v", free, got, inBasket)
	}
	if stampPath(t, src) != other {
		t.Errorf("the file that was in the way changed: was %+v, now %+v", other, stampPath(t, src))
	}
	if got := lastRecord(t, s.uidDir, id); got.State != stateRestored {
		t.Errorf("the last record is %q, want %q", got.State, stateRestored)
	}
}

// stampOf reads the metadata of an object still in the basket, so a test can compare the
// object at its new address with the object as the basket held it.
func stampOf(t *testing.T, id string, s listScratch) fileStamp {
	t.Helper()
	return stampPath(t, filepath.Join(s.uidDir, id))
}

// TestRestoreOccupiedDestinationIsAnErrorWithoutForce is FR-53's message and AC-20's second
// clause: exit 1, the object still in the basket, and the reason names the flag that would
// change the answer.
func TestRestoreOccupiedDestinationIsAnErrorWithoutForce(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "cfg.ini")
	writeFile(t, src)
	moveTo(t, s.x, "cfg.ini")
	writeFile(t, src)

	id := listIDFor(t, s.x, "cfg.ini")
	code, out, errOut := runFrom(t, s.x, "--restore="+id)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty: a failed restore has reported nothing as done", out)
	}
	// FR-53 gives this sentence; the quoting is the one quoteName gives, which matters for
	// an id with a space in it and is checked here rather than only in the quoting tests.
	want := "trash: cannot restore '" + id + "': destination exists (use -f)\n"
	if errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	// AC-20: the object is still in the basket. "Failed" has to mean "nothing moved", not
	// "the object is somewhere the message did not mention".
	if names := objectNames(t, s.uidDir); len(names) != 1 || names[0] != id {
		t.Errorf("the basket holds %v after the failed restore, want just %q", names, id)
	}
	// And the journal has not been told anything: a `restored` record for an object that
	// stayed put is the one entry that would make the next --list wrong about the basket.
	if got := lastRecord(t, s.uidDir, id); got.State != stateTrashed {
		t.Errorf("the last record is %q, want %q: a failed restore must not settle a record",
			got.State, stateTrashed)
	}
}

// TestRestoreDirectoryWithoutForceRefusesTheOccupiedParent covers the shape a user is most
// likely to hit: the object was a directory, and the user has since made a directory with the
// same name. NOREPLACE is what makes this an answer rather than a merge.
func TestRestoreDirectoryWithoutForceRefusesTheOccupiedParent(t *testing.T) {
	s := newListScratch(t)
	dir := filepath.Join(s.x, "build")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "out.o"))
	moveTo(t, s.x, "build")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	id := listIDFor(t, s.x, "build")
	code, _, errOut := runFrom(t, s.x, "--restore="+id)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "destination exists (use -f)") {
		t.Errorf("stderr = %q, want FR-53's occupied-destination sentence", errOut)
	}
	// The new, nearly empty directory is still the one at that path: a restore that merged
	// the two trees would leave the same object count and look like success.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("the directory the user made is not empty any more: %d entries", len(entries))
	}
}

// TestRestoreNeedsNoSpecialPermissionsForAnotherUsersObject is the quiet half of FR-53: the
// object is moved, not opened, so its mode and its owner do not stop the person who owns the
// basket. The kernel decides this by the permissions of the two directories, and a program
// that opened the object first would refuse a 0600 file it had just moved.
func TestRestoreNeedsNoSpecialPermissionsForAnotherUsersObject(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "secret")
	// No read or write permission for anyone, including the owner's own future self.
	writeFileNamed(t, src, 0o000, time.Unix(500, 0))
	moveTo(t, s.x, "secret")

	id := listIDFor(t, s.x, "secret")
	if code, out, errOut := runFrom(t, s.x, "--restore="+id); code != exitOK {
		t.Fatalf("--restore exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if stampPath(t, src).mode != 0o000 {
		t.Errorf("the restored object has mode %v, want the 000 it was moved with", stampPath(t, src).mode)
	}
}

// parkAt puts the test process itself in dir.
//
// runFrom leaves the process where it sent the program (3a's tests never removed a
// directory, so nothing needed to put it back), and 3b has cases whose whole point is a
// destination whose parent is gone. A test parked in the directory it removes fails in its
// own cleanup, for a reason that has nothing to do with the product.
func parkAt(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
}

// TestRestoreLeavesNoTraceOnAMissingParent is FR-53's first clause: no parent directory means
// an error for that record, and the object stays where it was. The empty journal is the point
// — the run must not have told the basket anything.
func TestRestoreLeavesNoTraceOnAMissingParent(t *testing.T) {
	s := newListScratch(t)
	deep := filepath.Join(s.x, "deep")
	if err := os.Mkdir(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(deep, "one.txt")
	writeFile(t, src)
	moveTo(t, deep, "one.txt")
	// The listing doubles as the way out of the directory the next line removes.
	parkAt(t, s.root)
	id := listIDFor(t, s.root, "one.txt")
	// The record points at <x>/deep/one.txt; the directory it names as the parent is what the
	// restore needs, and taking it away is the case.
	if err := os.Remove(deep); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runFrom(t, s.root, "--restore="+id)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "cannot restore '"+id+"'") {
		t.Errorf("stderr = %q, want the record error naming the id", errOut)
	}
	if names := objectNames(t, s.uidDir); len(names) != 1 {
		t.Errorf("the basket holds %v, want the object still in it", names)
	}
	if got := lastRecord(t, s.uidDir, id); got.State != stateTrashed {
		t.Errorf("the last record is %q, want %q", got.State, stateTrashed)
	}
}

// TestRestoreTwiceInARowIsAnErrorOnTheSecondRun is the settled-record refusal seen through the
// command a user would actually write twice: the second invocation cannot find the object, and
// the reason it gives must be about the object rather than about the syntax.
func TestRestoreTwiceInARowIsAnErrorOnTheSecondRun(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	if code, out, errOut := runFrom(t, s.x, "--restore="+id); code != exitOK {
		t.Fatalf("first --restore exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	code, _, errOut := runFrom(t, s.x, "--restore="+id)
	if code != exitFailure {
		t.Fatalf("second --restore exit = %d, want %d, stderr %q", code, exitFailure, errOut)
	}
	if want := "the object was already restored"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want it to say %q", errOut, want)
	}
	// And the second run wrote no record: `restored` twice for one object would read as two
	// objects having come back.
	restored := 0
	for _, rec := range journalRecords(t, s.uidDir) {
		if rec.State == stateRestored {
			restored++
		}
	}
	if restored != 1 {
		t.Errorf("the journal holds %d restored records, want exactly 1", restored)
	}
}

// TestRestoreTakesTheIdTheMachineListingPrinted closes the loop README promises: the `id' from
// `--list --json' is handed to `--restore' after being decoded by the rule the same file
// states. The composition is what is under test, not either half — 3a proved the id survives
// the document, and the tests above prove a named id comes back — so this uses a name that no
// shell could have carried, takes the id out of the machine output, and gives the bytes to the
// mode.
//
// The lesson this repeats is L-17 from 3a: an interface two programs share is only known to
// work where a test crosses it.
func TestRestoreTakesTheIdTheMachineListingPrinted(t *testing.T) {
	s := newListScratch(t)
	name := "caf\xe9.bin"
	src := filepath.Join(s.x, name)
	payload := []byte("payload\xff")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	moveTo(t, s.x, name)

	code, out, errOut := runFrom(t, s.x, "--list", "--all", "--json")
	if code != exitOK {
		t.Fatalf("--list --all --json exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	var shown struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSuffix(out, "\n")), &shown); err != nil {
		t.Fatalf("the line is not JSON (%v):\n%s", err, out)
	}
	id, err := decodeDocumentedName(shown.ID)
	if err != nil {
		t.Fatalf("the rule README states does not apply to the id it printed (%q): %v", shown.ID, err)
	}

	if code, out, errOut := runFrom(t, s.x, "--restore="+id); code != exitOK {
		t.Fatalf("--restore %q exit = %d, stdout %q, stderr %q", id, code, out, errOut)
	}

	got, err := os.ReadDir(s.x)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("%s holds %d entries, want the one restored name", s.x, len(got))
	}
	if got[0].Name() != name {
		t.Errorf("the restored name is %q, want the bytes %q", got[0].Name(), name)
	}
	body, err := os.ReadFile(filepath.Join(s.x, got[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != string(payload) {
		t.Errorf("the restored bytes are %q, want %q", body, payload)
	}
}
