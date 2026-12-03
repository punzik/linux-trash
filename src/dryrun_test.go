package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// --dry-run (FR-38), AC-25. The property these tests hold is that a dry run reports a
// plan and changes nothing, so most of them assert on the *absence* of change: the operand
// is still there, the journal was not written, and where no basket existed there is still
// none. A test that only read stderr would pass on a build that moved the file and printed
// the plan as well.
//
// The basket of these runs is resolved by the engine itself, because that resolution is
// what 2e changed: openTrashDirsReadOnly is reachable through basketFor and nowhere else,
// so installing a basket by hand (the moveengine_test.go fixture) would test the wrong
// code. Two consequences are handled by dryRunScratch: the basket name is one this file
// owns, and a basket that already exists under that name stops the test rather than being
// removed.

// dryRunBasketName is the §6 override these runs use. A build that forgot the read-only
// rule creates this directory at the root of the scratch filesystem, and the cleanup
// removes it; the same build running under the default name would have written into a real
// basket.
const dryRunBasketName = "trash-dryrun-test"

// dryRunScratch points the basket at dryRunBasketName and returns the filesystem root the
// engine will resolve for scratch together with the path that basket would live at.
func dryRunScratch(t *testing.T, scratch string) (fsRoot, basketPath string) {
	t.Helper()
	t.Setenv("TRASH_DIRNAME", dryRunBasketName)
	sel, err := fsRootOf(scratch)
	if err != nil {
		t.Fatalf("fsRootOf(%s): %v", scratch, err)
	}
	path := filepath.Join(sel.root, dryRunBasketName)
	// The name is ours to remove only because it is ours to begin with: a name that
	// already has a basket behind it is not this test's to delete, whatever the run does
	// with it (NFR-4). The test stops instead, which is also the louder outcome for a
	// developer whose earlier broken run left one behind.
	if _, err := lstatPath(path); err == nil {
		t.Fatalf("%s already exists; refusing to run against a basket this test did not make", path)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(path); err != nil {
			t.Errorf("remove %s: %v", path, err)
		}
	})
	return sel.root, path
}

// dryRunBasket creates the basket the engine will find on its own, with the modes FR-25
// gives it, and returns the per-user directory.
func dryRunBasket(t *testing.T, basketPath string) string {
	t.Helper()
	uidPath := filepath.Join(basketPath, strconv.Itoa(os.Getuid()))
	for _, mk := range []struct {
		path string
		mode uint32
	}{
		{basketPath, trashRootMode},
		{uidPath, perUserMode},
	} {
		if err := os.Mkdir(mk.path, 0o700); err != nil && !os.IsExist(err) {
			t.Fatalf("mkdir %s: %v", mk.path, err)
		}
		if err := syscall.Chmod(mk.path, mk.mode); err != nil {
			t.Fatalf("chmod %s: %v", mk.path, err)
		}
	}
	return uidPath
}

func TestDryRunMovesNothingAndPlansTheName(t *testing.T) {
	// AC-25: the plan is reported, the operand stays where it was, and no basket appears
	// where there was none (FR-38, rev.27).
	fixedMoveClock(t)
	scratch := t.TempDir()
	_, basketPath := dryRunScratch(t, scratch)
	dir := filepath.Join(scratch, "dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o640); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	o := newOptions()
	o.recursive, o.dryRun = true, true
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	s := newRunState(o, nil, out, errOut)
	t.Cleanup(func() { s.close() })

	dst, err := s.moveOperand(dir)
	if err != nil {
		t.Fatalf("moveOperand: %v (stderr %q)", err, errOut.String())
	}
	want := filepath.Join(basketPath, strconv.Itoa(os.Getuid()), "261128112233-dir")
	if dst != want {
		t.Errorf("plan = %q, want %q", dst, want)
	}
	if wantLine := "trash: (dry-run) " + quoteName(dir) + " -> " + quoteName(want) + "\n"; errOut.String() != wantLine {
		t.Errorf("stderr = %q, want %q", errOut.String(), wantLine)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty: nothing moved, so there is nothing for stdout to say", out.String())
	}
	for _, name := range []string{"a", "b"} {
		if _, err := lstatPath(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: the operand tree changed: %v", name, err)
		}
	}
	if _, err := lstatPath(basketPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("basket %s: err = %v, want it absent: reporting a plan must not create the basket (AC-25)",
			basketPath, err)
	}
	// The plan is only honest if the name limit it was truncated to came from somewhere.
	// With no basket the engine asks the filesystem root for it; asking the basket path
	// instead answers ENOENT and falls back to the assumed 255, and that estimate is
	// announced - so an announcement here means the engine read a path that does not
	// exist (rev.27).
	if strings.Contains(errOut.String(), "name limit") {
		t.Errorf("stderr = %q, want no name-limit estimate: the root can be read", errOut.String())
	}
}

func TestDryRunIsSilentAboutVerbose(t *testing.T) {
	// FR-38: `-v` says nothing. `trashed …` would report a move that did not happen, and
	// the (dry-run) line already names the operand and the plan, so this silence is the
	// absence of a lie rather than a missing feature.
	fixedMoveClock(t)
	scratch := t.TempDir()
	dryRunScratch(t, scratch)
	src := filepath.Join(scratch, "note")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	o := newOptions()
	o.dryRun, o.verbose = true, true
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	s := newRunState(o, nil, out, errOut)
	t.Cleanup(func() { s.close() })
	if _, err := s.moveOperand(src); err != nil {
		t.Fatalf("moveOperand: %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}
	if !strings.Contains(errOut.String(), "(dry-run)") {
		t.Errorf("stderr = %q, want the (dry-run) line", errOut.String())
	}
}

func TestDryRunUsesAnExistingBasketForCollisions(t *testing.T) {
	// The plan has to be the name the real run would have claimed. Where a basket exists,
	// that name skips what the basket already holds, so the probe runs for real - reading
	// a directory is not the change FR-38 forbids.
	fixedMoveClock(t)
	scratch := t.TempDir()
	_, basketPath := dryRunScratch(t, scratch)
	uidPath := dryRunBasket(t, basketPath)
	taken := "261128112233-note"
	if err := os.WriteFile(filepath.Join(uidPath, taken), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(scratch, "note")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}

	o := newOptions()
	o.dryRun = true
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	s := newRunState(o, nil, out, errOut)
	t.Cleanup(func() { s.close() })
	dst, err := s.moveOperand(src)
	if err != nil {
		t.Fatalf("moveOperand: %v", err)
	}
	want := filepath.Join(uidPath, taken+"-1")
	if dst != want {
		t.Errorf("plan = %q, want %q: a taken name has to move the plan along", dst, want)
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("operand gone: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(uidPath, taken)); err != nil || string(body) != "old" {
		t.Errorf("basket entry %s = %q/%v, want it untouched", taken, body, err)
	}
	if _, err := lstatPath(filepath.Join(uidPath, indexName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("journal err = %v, want absent: a plan is not a staged move", err)
	}
}

func TestDryRunPlansWhereOnlyTheTrashRootExists(t *testing.T) {
	// The half of FR-38 that costs something: `<trash>` exists but `<trash>/<uid>` does
	// not, and a real run would create the per-user directory here. A dry run names the
	// path inside it without creating it, and without probing names in a directory that
	// is not there.
	fixedMoveClock(t)
	scratch := t.TempDir()
	_, basketPath := dryRunScratch(t, scratch)
	if err := os.Mkdir(basketPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Chmod(basketPath, trashRootMode); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(scratch, "note")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	o := newOptions()
	o.dryRun = true
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	s := newRunState(o, nil, out, errOut)
	t.Cleanup(func() { s.close() })
	dst, err := s.moveOperand(src)
	if err != nil {
		t.Fatalf("moveOperand: %v", err)
	}
	want := filepath.Join(basketPath, strconv.Itoa(os.Getuid()), "261128112233-note")
	if dst != want {
		t.Errorf("plan = %q, want %q", dst, want)
	}
	if _, err := lstatPath(filepath.Join(basketPath, strconv.Itoa(os.Getuid()))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the per-user directory err = %v, want it absent: the plan must not create it", err)
	}
}

func TestDryRunStillRefusesAnUnsafeBasket(t *testing.T) {
	// rev.27: the checks of FR-26 keep their force under --dry-run. Reporting a plan that
	// the real run would have refused is the same lie as reporting a move that did not
	// happen, so an unusable basket is a refusal here too - and no plan line with it.
	fixedMoveClock(t)
	scratch := t.TempDir()
	_, basketPath := dryRunScratch(t, scratch)
	uidPath := dryRunBasket(t, basketPath)
	if err := syscall.Chmod(uidPath, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(scratch, "note")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	o := newOptions()
	o.dryRun = true
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	s := newRunState(o, nil, out, errOut)
	t.Cleanup(func() { s.close() })
	if _, err := s.moveOperand(src); err == nil {
		t.Fatal("the unsafe basket was accepted; FR-26 has to refuse it under --dry-run too")
	}
	if strings.Contains(errOut.String(), "(dry-run)") {
		t.Errorf("stderr = %q, want no plan line next to a refusal", errOut.String())
	}
}

func TestDryRunRefusesABasketRootOnAnotherDevice(t *testing.T) {
	// The finding 1 of the 2e review, and the reason the plan asks the *nearest existing
	// ancestor* rather than the operand's root: `.trash` is allowed to be a mount point on
	// another device, and the per-user directory a real run creates there lives inside that
	// mount, so FR-21 refuses. A dry run that took ENOENT for <uid> as "nothing to compare"
	// printed a plan for a move the real run would refuse.
	//
	// No mount is needed to produce the state: the engine is handed a basket whose `.trash`
	// descriptor is on another device and whose <uid> is missing, which is exactly what a
	// bind mount over `.trash` gives.
	fixedMoveClock(t)
	scratch := t.TempDir()
	other := writableDirOnOtherDevice(t, scratch)
	otherFD, err := openatDir(atFDCWD, other, true)
	if err != nil {
		t.Fatalf("open %s: %v", other, err)
	}
	src := filepath.Join(scratch, "note")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	sel, err := fsRootOf(scratch)
	if err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	basketPath := filepath.Join(sel.root, dryRunBasketName)
	o := newOptions()
	o.dryRun = true
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	s := newRunState(o, nil, out, errOut)
	t.Cleanup(func() { s.close() })
	s.baskets[sel.root] = &runBasket{
		dirs: &trashDirs{
			fsRoot: sel.root, trashPath: basketPath,
			uidPath: filepath.Join(basketPath, strconv.Itoa(uid)),
			uid:     uid, owner: uid,
			rootFD: -1, trashFD: otherFD, uidFD: -1, absent: true,
		},
		nameMax: defaultNameMax,
	}

	if _, err := s.moveOperand(src); err == nil {
		t.Fatal("the plan was accepted: a basket root on another device has to be refused (FR-21)")
	} else if !strings.Contains(err.Error(), "cross-device") {
		t.Errorf("err = %v, want the cross-device refusal", err)
	}
	if strings.Contains(errOut.String(), "(dry-run)") {
		t.Errorf("stderr = %q, want no plan line next to a refusal", errOut.String())
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("the operand moved: %v", err)
	}
}

func TestDryRunGuessesTheNameLimitOnce(t *testing.T) {
	// The last resort of rev.27: with no basket the limit comes from the filesystem root,
	// and only when even that cannot be read does the engine assume 255. The assumption
	// decides how a long name is truncated, so it has to be said - once, not per operand.
	missing := filepath.Join(t.TempDir(), "not-mounted")
	dirs := &trashDirs{fsRoot: missing, uidPath: filepath.Join(missing, dryRunBasketName, "1000"),
		absent: true, rootFD: -1, trashFD: -1, uidFD: -1}
	errOut := &bytes.Buffer{}
	s := &runState{o: newOptions(), stderr: errOut}
	s.o.dryRun = true

	for i := 0; i < 2; i++ {
		nameMax, err := s.nameLimitOf(dirs)
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		if nameMax != defaultNameMax {
			t.Errorf("call %d: limit = %d, want the assumed %d", i+1, nameMax, defaultNameMax)
		}
	}
	if n := strings.Count(errOut.String(), "the name limit of"); n != 1 {
		t.Errorf("stderr mentions the estimate %d times, want exactly 1:\n%s", n, errOut.String())
	}

	// The real run has no such fallback: it is about to write the name, and a limit it
	// cannot read is a reason to stop.
	s.o.dryRun = false
	if _, err := s.nameLimitOf(dirs); err == nil {
		t.Error("a run that writes accepted an unreadable name limit")
	}
}

func TestDryRunMissingOperandExitsOne(t *testing.T) {
	// AC-25, second half: the option changes what a successful operand does, not what a
	// failed one costs. The exit code stays 1 and the refusal is the ordinary one.
	dir := t.TempDir()
	code, out, errOut := runRemovedStrings([]string{"--dry-run", filepath.Join(dir, "missing")}, "")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if strings.Contains(errOut, "(dry-run)") {
		t.Errorf("stderr = %q, want no plan line for an operand that was refused", errOut)
	}
	if !strings.Contains(errOut, "No such file or directory") {
		t.Errorf("stderr = %q, want the ordinary refusal", errOut)
	}
}

func TestDryRunRefusedOperandGetsNoPlanLine(t *testing.T) {
	// AC-25 (rev.27): a refusal gives exit 1 and no (dry-run) line *for that operand*,
	// while the operand that would have moved is still reported. One run, two operands, so
	// the test cannot pass by accident of ordering.
	dir := t.TempDir()
	_, basketPath := dryRunScratch(t, dir)
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "inside"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runRemovedStrings([]string{"--dry-run", good, bad}, "")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut, "(dry-run) "+quoteName(good)) {
		t.Errorf("stderr = %q, want the plan of the operand that would have moved", errOut)
	}
	if strings.Contains(errOut, "(dry-run) "+quoteName(bad)) {
		t.Errorf("stderr = %q, want no plan line for the refused directory", errOut)
	}
	if _, err := lstatPath(good); err != nil {
		t.Errorf("the good operand moved during a dry run: %v", err)
	}
	if _, err := lstatPath(basketPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("basket %s appeared: %v", basketPath, err)
	}
}

func TestDryRunStillAsksTheQuestion(t *testing.T) {
	// rev.27: --dry-run changes the outcome of a move, not the questions asked before it.
	// The answer is what decides whether a plan is reported at all, which is the same rule
	// FR-13 has always had and is the reason the prompter could not simply be skipped.
	for _, answer := range []struct {
		text   string
		wants  bool
		reason string
	}{
		{"y\n", true, "an answered question has to reach the plan"},
		{"n\n", false, "a refused question must not report a plan"},
	} {
		t.Run(answer.text, func(t *testing.T) {
			dir := t.TempDir()
			_, basketPath := dryRunScratch(t, dir)
			src := filepath.Join(dir, "note")
			if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, errOut := runRemovedStrings([]string{"-i", "--dry-run", src}, answer.text)
			if code != 0 {
				t.Fatalf("exit = %d, stderr = %q", code, errOut)
			}
			if !strings.Contains(errOut, "remove regular file") {
				t.Errorf("stderr = %q, want the question of FR-13: %s", errOut, answer.reason)
			}
			if got := strings.Contains(errOut, "(dry-run)"); got != answer.wants {
				t.Errorf("stderr = %q, plan reported = %v, want %v", errOut, got, answer.wants)
			}
			if _, err := lstatPath(src); err != nil {
				t.Errorf("the operand moved: %v", err)
			}
			if _, err := lstatPath(basketPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("basket %s appeared: %v", basketPath, err)
			}
		})
	}
}
