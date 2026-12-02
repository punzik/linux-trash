package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The engine tests drive a real move and then read what the filesystem and the journal
// say about it. The basket is handed to the engine rather than looked up by it: that
// keeps each test's journal private (the assertions read it whole) and lets the
// cross-device case be produced with two real devices instead of a mount table that
// only claims to disagree.

type testEngine struct {
	s       *runState
	dirs    *trashDirs
	out     *bytes.Buffer
	errOut  *bytes.Buffer
	scratch string
}

// newTestEngine builds the engine for one test. basketOn names the directory the
// basket is built under; it defaults to the scratch directory, and a test that wants a
// destination on another device passes a path that lives elsewhere.
func newTestEngine(t *testing.T, o *options, basketOn ...string) *testEngine {
	t.Helper()
	scratch := t.TempDir()
	if o == nil {
		o = newOptions()
	}
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	// The answers of this run are empty and stdin is not a terminal, which is what an
	// engine driven by a test that says nothing gets: no question of FR-13 is answered
	// yes, and none is even asked unless -i is on. A test that wants to answer uses
	// feed.
	s := newRunState(o, nil, out, errOut)

	root := scratch
	if len(basketOn) > 0 {
		root = basketOn[0]
	}
	dirs := installTestBasket(t, s, scratch, root)
	t.Cleanup(func() { s.close() })
	return &testEngine{s: s, dirs: dirs, out: out, errOut: errOut, scratch: scratch}
}

// installTestBasket builds a basket under root and installs it in s under the filesystem
// root the engine will resolve for it, then returns the handles. A test that constructs
// its own runState — one that needs writers other than the fixture's buffers — calls this
// instead of copying the setup, because a run without a basket of its own writes its
// journal into the real /tmp/.trash of whoever runs the tests.
func installTestBasket(t *testing.T, s *runState, operandRoot, basketRoot string) *trashDirs {
	t.Helper()
	uid := os.Getuid()
	trashPath := filepath.Join(basketRoot, trashDirName)
	uidPath := filepath.Join(trashPath, strconv.Itoa(uid))
	for _, mk := range []struct {
		path string
		mode uint32
	}{
		{trashPath, trashRootMode},
		{uidPath, perUserMode},
	} {
		if err := os.Mkdir(mk.path, 0o700); err != nil && !os.IsExist(err) {
			t.Fatalf("mkdir %s: %v", mk.path, err)
		}
		// mkdir applies the umask; the engine sets the mode afterwards for the same
		// reason (FR-25), and the fixture has to match.
		if err := syscall.Chmod(mk.path, mk.mode); err != nil {
			t.Fatalf("chmod %s: %v", mk.path, err)
		}
	}
	uidFD, err := syscall.Open(uidPath, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", uidPath, err)
	}
	dirs := &trashDirs{
		fsRoot: basketRoot, trashPath: trashPath, uidPath: uidPath,
		uid: uid, owner: uid, rootFD: -1, trashFD: -1, uidFD: uidFD,
	}
	b := &runBasket{dirs: dirs, nameMax: defaultNameMax}
	// The key is the filesystem root the engine resolves for the *operand*, while the
	// basket's own fields say where the basket is. Keeping the two apart is the whole
	// point of the cross-device test: a basket on another device has to be found under
	// the operand's key, or the run would open a real basket instead of reporting FR-21.
	sel, err := fsRootOf(operandRoot)
	if err != nil {
		t.Fatalf("fsRootOf(%s): %v", operandRoot, err)
	}
	s.baskets[sel.root] = b
	return dirs
}

// journalRecords returns the journal of this engine's basket as parsed records.
func (e *testEngine) journalRecords(t *testing.T) []indexRecord {
	t.Helper()
	var out []indexRecord
	for _, line := range journalLinesOf(t, e.dirs) {
		var rec indexRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// basketNames lists the moved objects in the per-user basket directory. The journal is
// excluded: it is the thing the tests read, not a thing that moved.
func (e *testEngine) basketNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(e.dirs.uidPath)
	if err != nil {
		t.Fatalf("readdir %s: %v", e.dirs.uidPath, err)
	}
	var names []string
	for _, en := range entries {
		if en.Name() == indexName {
			continue
		}
		names = append(names, en.Name())
	}
	return names
}

func TestMoveWritesBothJournalPhasesAndLeavesTheOperandGone(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(src, []byte("hello"), 0o640); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)

	dst, err := e.s.moveOperand(src)
	if err != nil {
		t.Fatalf("moveOperand: %v", err)
	}
	if _, err := lstatPath(src); err != syscall.ENOENT {
		t.Errorf("operand is still there: %v", err)
	}
	wantName := "261128112233-note.txt"
	if dst != filepath.Join(e.dirs.uidPath, wantName) {
		t.Errorf("destination = %q, want %q", dst, filepath.Join(e.dirs.uidPath, wantName))
	}
	if names := e.basketNames(t); len(names) != 1 || names[0] != wantName {
		t.Errorf("basket holds %v, want [%s]", names, wantName)
	}

	records := e.journalRecords(t)
	if len(records) != 2 {
		t.Fatalf("journal has %d records, want 2: %v", len(records), records)
	}
	staged, committed := records[0], records[1]
	if staged.State != stateStaged || committed.State != stateTrashed {
		t.Errorf("states = %q then %q, want %q then %q",
			staged.State, committed.State, stateStaged, stateTrashed)
	}
	if staged.ID != committed.ID || string(staged.ID) != wantName {
		t.Errorf("ids = %q/%q, want both %q", staged.ID, committed.ID, wantName)
	}
	// FR-41: the directory part of src is the resolved path, the last component is
	// what the user typed.
	if string(staged.Src) != src {
		t.Errorf("src = %q, want %q", staged.Src, src)
	}
	if staged.UTC != testStamp.Format(timeRFC3339Test) || committed.UTC != staged.UTC {
		t.Errorf("utc = %q/%q, want both %q", staged.UTC, committed.UTC, testStamp.Format(timeRFC3339Test))
	}
	if staged.Type != "file" || staged.Mode != "0640" || staged.Size != 5 || staged.Nlink != 1 {
		t.Errorf("record = type %q mode %q size %d nlink %d, want file/0640/5/1",
			staged.Type, staged.Mode, staged.Size, staged.Nlink)
	}
	st, err := lstatPath(filepath.Join(e.dirs.uidPath, wantName))
	if err != nil {
		t.Fatal(err)
	}
	if staged.Dev != st.Dev || staged.Ino != st.Ino {
		t.Errorf("record dev/ino = %d/%d, object has %d/%d", staged.Dev, staged.Ino, st.Dev, st.Ino)
	}
	if staged.UID != os.Getuid() {
		t.Errorf("uid = %d, want %d", staged.UID, os.Getuid())
	}
}

const timeRFC3339Test = "2006-01-02T15:04:05Z07:00"

func TestMoveIsRefusedWhenTheJournalCannotBeOpened(t *testing.T) {
	// FR-43: "if the journal cannot be written, the operation is not performed". The
	// way to ask that of the real code without filling a filesystem is a journal that
	// refuses to be opened for writing at all: the engine never reaches the rename.
	fixedMoveClock(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "f")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	journalPath := filepath.Join(e.dirs.uidPath, indexName)
	if err := os.WriteFile(journalPath, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(journalPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores the mode of the journal")
	}

	_, err := e.s.moveOperand(src)
	if err == nil {
		t.Fatal("move succeeded with an unwritable journal")
	}
	if !strings.Contains(err.Error(), "cannot open "+quoteName(indexName)) {
		t.Errorf("error = %v, want the refusal to name the journal it could not open", err)
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("operand was moved although the journal could not be written: %v", err)
	}
	if names := e.basketNames(t); len(names) != 0 {
		t.Errorf("basket holds %v, want nothing but the journal", names)
	}
}

func TestMoveSecondFileSameNameTakesASuffix(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	e := newTestEngine(t, nil)
	for _, content := range []string{"one", "two", "three"} {
		src := filepath.Join(dir, "same")
		if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.moveOperand(src); err != nil {
			t.Fatalf("move %s: %v", content, err)
		}
	}
	names := e.basketNames(t)
	want := []string{"261128112233-same", "261128112233-same-1", "261128112233-same-2"}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("basket holds %v, want %v", names, want)
	}
	// FR-32: a suffix is only ever tried for a name that is really taken, so the
	// journal carries exactly one pair per move.
	if records := e.journalRecords(t); len(records) != 6 {
		t.Errorf("journal has %d records, want 6 (two per move, none for a probed name)", len(records))
	}
}

func TestMoveRefusesWhenTheBasketIsOnAnotherDevice(t *testing.T) {
	// FR-21 against the real destination. The operand is on this scratch directory's
	// filesystem and the basket the engine was given is on another one: a rename would
	// be EXDEV, and the spec's answer is to refuse before trying.
	fixedMoveClock(t)
	dir := t.TempDir()
	other := writableDirOnOtherDevice(t, dir)
	if other == "" {
		t.Skip("no second writable filesystem on this machine")
	}
	src := filepath.Join(dir, "x")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil, other)

	_, err := e.s.moveOperand(src)
	if err == nil {
		t.Fatal("move succeeded across devices")
	}
	if !strings.Contains(err.Error(), "cross-device trash destination") {
		t.Errorf("error = %v, want the FR-21 message", err)
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("operand was touched: %v", err)
	}
	if lines := journalLinesOf(t, e.dirs); len(lines) != 0 {
		t.Errorf("journal = %v, want empty: nothing was attempted", lines)
	}
}

// testBasketOverride points the §6 override at a basket name this test owns, in the
// filesystem root that `dir` lives in, and returns the path the basket would get. The name
// carries the pid: these baskets live at the root of a real filesystem, where two suites
// run at once by anyone who runs the tests in parallel or runs mutants side by side. The
// fixture removes the basket on the way out — a basket left at a real root is a basket the
// next run of the program finds and uses.
func testBasketOverride(t *testing.T, dir, prefix string) string {
	t.Helper()
	root, err := fsRootOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	name := prefix + "-" + strconv.Itoa(os.Getpid())
	t.Setenv(trashDirNameVar, name)
	basketPath := filepath.Join(root.root, name)
	if _, err := lstatPath(basketPath); !os.IsNotExist(err) {
		t.Fatalf("%s already exists (lstat: %v): the test needs it absent", basketPath, err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(basketPath); err != nil {
			t.Logf("cleanup %s: %v", basketPath, err)
		}
	})
	return basketPath
}

func TestCrossDeviceFixtureDoesNotBasketTheSharedRoot(t *testing.T) {
	// The basket a fixture installs has to live inside the directory the fixture made.
	// The candidate of writableDirOnOtherDevice is a shared filesystem root — /dev/shm
	// here — and a `.trash` created there is a real basket: the next run of the program
	// finds it and writes its journal into it. The first version of that helper handed the
	// candidate itself to the fixture, which left /dev/shm/.trash/<uid> behind.
	dir := t.TempDir()
	other := writableDirOnOtherDevice(t, dir)
	if other == "" {
		t.Skip("no second writable filesystem on this machine")
	}
	// The helper's answer must not be a filesystem root: a basket is built under whatever
	// the caller is given, and the engine picks the same root this call returns.
	otherRoot, err := fsRootOf(other)
	if err != nil {
		t.Skipf("fsRootOf(%s): %v — the machine gives no canonical second device", other, err)
	}
	// The promise of the helper is that it answers with a directory it created and removes
	// on the way out, not with a shared directory it happened to find: a basket built under
	// a directory the fixture does not own outlives the run, and the next run of the
	// program finds it and writes its journal there. The fixture's own name is what says
	// ownership, so that is the check — and it holds whatever the mount table looks like.
	// It used to be a comparison against fsRootOf ("is the answer a filesystem root"),
	// which on this machine cannot fire at all: /dev/shm is a plain directory of a tmpfs
	// mounted at /dev, so an answer built from a candidate is never the root of its
	// filesystem, and the mutant that hands the candidate straight back walked through
	// every stage of this project leaving /dev/shm/.trash behind. Found when the mutation
	// matrix was run on an honest copy of the tree (docs/stage2.md, the 2d report).
	if base := filepath.Base(other); !strings.HasPrefix(base, "trash-crossdev-") {
		t.Fatalf("writableDirOnOtherDevice returned %s (root %s), not a directory it created: the basket built under it outlives the test", other, otherRoot.root)
	}
	shared, err := fsRootOf(filepath.Dir(other))
	if err != nil {
		t.Fatal(err)
	}
	basketPath := filepath.Join(shared.root, trashDirName)
	// The check is about a basket appearing, not about one existing: a machine where
	// somebody really trashed something onto this tmpfs is not broken, and failing its gate
	// would be the test lying about the code.
	_, existedErr := lstatPath(basketPath)
	basketWasThere := existedErr == nil

	e := newTestEngine(t, nil, other)

	if !strings.HasPrefix(e.dirs.uidPath, other+string(filepath.Separator)) {
		t.Errorf("the basket is at %s, outside the directory the fixture created (%s)",
			e.dirs.uidPath, other)
	}
	if _, err := lstatPath(basketPath); err == nil && !basketWasThere {
		t.Errorf("%s was created: a basket in a shared root outlives the test and is the basket the next run uses", basketPath)
	}
}

func TestMoveCarriesASymlinkAndNotItsTarget(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	if _, err := e.s.moveOperand(link); err != nil {
		t.Fatalf("moveOperand: %v", err)
	}
	if _, err := lstatPath(target); err != nil {
		t.Errorf("the target of the link moved with it: %v", err)
	}
	if _, err := lstatPath(link); err != syscall.ENOENT {
		t.Errorf("the link is still there: %v", err)
	}
	records := e.journalRecords(t)
	if len(records) != 2 || records[0].Type != "symlink" {
		t.Fatalf("records = %v, want a symlink pair", records)
	}
	// The basket holds a link, not a copy of the file (FR-33).
	moved := filepath.Join(e.dirs.uidPath, "261128112233-link")
	st, err := lstatPath(moved)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
		t.Errorf("in the basket the object is mode %#o, want a symlink", st.Mode)
	}
}

func TestMoveCarriesADanglingSymlink(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	link := filepath.Join(dir, "dangling")
	if err := os.Symlink("nowhere", link); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	if _, err := e.s.moveOperand(link); err != nil {
		t.Fatalf("a dangling link must move as itself (FR-33): %v", err)
	}
	if _, err := os.Readlink(filepath.Join(e.dirs.uidPath, "261128112233-dangling")); err != nil {
		t.Errorf("the moved link does not read back: %v", err)
	}
}

// A refusal must not leave a trash directory behind: what a refusal does to the
// filesystem is nothing. The basket is named through the §6 override so the test can
// look for it without touching the real one, and it is removed on the way out.
func TestRefusalDoesNotCreateTheBasket(t *testing.T) {
	dir := t.TempDir()
	basketPath := testBasketOverride(t, dir, "trash-refusal-test")

	s := newRunState(newOptions(), nil, &bytes.Buffer{}, &bytes.Buffer{})
	defer s.close()

	victim := filepath.Join(dir, "dir")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.moveOperand(victim); err == nil {
		t.Fatal("a directory without -r|-d moved")
	}
	if _, err := lstatPath(basketPath); !os.IsNotExist(err) {
		t.Errorf("the refused operand created %s (lstat: %v)", basketPath, err)
	}

	// A move, in contrast, is the step that is allowed to create it.
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.moveOperand(file); err != nil {
		t.Fatalf("moveOperand: %v", err)
	}
	if _, err := lstatPath(basketPath); err != nil {
		t.Errorf("the move did not create %s: %v", basketPath, err)
	}
}
