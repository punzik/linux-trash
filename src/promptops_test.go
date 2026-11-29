package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The questions of FR-12 and FR-13 seen through the engine: what a "no" costs, what a
// "yes" lets happen, and what either one leaves on the filesystem. The decisions
// themselves are tested one file earlier, away from the move path.

func interactiveOptions() *options {
	o := newOptions()
	o.mark("-i")
	o.interactive = interactiveAlways
	return o
}

func TestDeclinedOperandStaysAndIsNotAnError(t *testing.T) {
	// FR-13: the answer "no" leaves the operand where it is, and the refusal does not
	// make the exit code report a failure. This is the difference between a user who
	// said no and a check that rejected the operand: the second one exits 1 with a
	// message, and the loop must not confuse them.
	fixedMoveClock(t)
	dir := t.TempDir()
	victim := filepath.Join(dir, "keepme")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := newTestEngine(t, interactiveOptions())
	e.feed("n\n", false)
	if code := e.s.runOperands([]string{victim}); code != exitOK {
		t.Errorf("exit = %d, want %d: declining a question is not a failure (FR-13)", code, exitOK)
	}
	if _, err := lstatPath(victim); err != nil {
		t.Errorf("the declined operand moved: %v", err)
	}
	if lines := journalLinesOf(t, e.dirs); len(lines) != 0 {
		t.Errorf("journal = %v, want empty", lines)
	}
	if want := "trash: remove regular file " + quoteName(victim) + "? "; e.errOut.String() != want {
		t.Errorf("stderr = %q, want the question and nothing else", e.errOut.String())
	}
	if e.out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing: -v is off and nothing was trashed", e.out.String())
	}
}

func TestDeclineDoesNotStopAFailFastRun(t *testing.T) {
	// FR-13: an answer of "no" is neither an error nor a reason for --fail-fast to stop.
	// The two rules read the same branch of the operand loop, and counting a decline as
	// a failure there ends the run on the first refusal — which is what `-I` does and is
	// exactly what a per-operand refusal must not do.
	fixedMoveClock(t)
	dir := t.TempDir()
	declined := filepath.Join(dir, "keepme")
	agreed := filepath.Join(dir, "take")
	for _, p := range []string{declined, agreed} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	o := interactiveOptions()
	o.failFast = true
	e := newTestEngine(t, o)
	e.feed("n\ny\n", false)
	if code := e.s.runOperands([]string{declined, agreed}); code != exitOK {
		t.Errorf("exit = %d, want %d", code, exitOK)
	}
	if _, err := lstatPath(declined); err != nil {
		t.Errorf("the declined operand moved: %v", err)
	}
	if _, err := lstatPath(agreed); !os.IsNotExist(err) {
		t.Errorf("the operand after a refusal was never asked (lstat: %v): --fail-fast stopped on a "+
			"decline, which is not a failure (FR-13)", err)
	}
}

func TestDeclinedOperandDoesNotCreateTheBasket(t *testing.T) {
	// The question sits before the destination is opened for the same reason FR-9's
	// refusal does: "no" must not leave a <root>/.trash/<uid> pair behind on a
	// filesystem nothing was moved into. The basket is renamed through the §6 override
	// so the test can look for it without touching the real one.
	fixedMoveClock(t)
	dir := t.TempDir()
	root, err := fsRootOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(trashDirNameVar, "trash-decline-test")
	basketPath := filepath.Join(root.root, "trash-decline-test")
	if _, err := lstatPath(basketPath); !os.IsNotExist(err) {
		t.Fatalf("%s already exists (lstat: %v): the test needs it absent", basketPath, err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(basketPath); err != nil {
			t.Logf("cleanup %s: %v", basketPath, err)
		}
	})

	victim := filepath.Join(dir, "f")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := interactiveOptions()
	s := newRunState(o, strings.NewReader("n\n"), &bytes.Buffer{}, &bytes.Buffer{})
	defer s.close()
	if _, err := s.moveOperand(victim); !errors.Is(err, errDeclined) {
		t.Fatalf("moveOperand = %v, want errDeclined", err)
	}
	if _, err := lstatPath(basketPath); !os.IsNotExist(err) {
		t.Errorf("the declined operand created %s (lstat: %v)", basketPath, err)
	}
}

func TestAgreedOperandMovesAfterTheQuestion(t *testing.T) {
	// The other half of the answer: "y" moves the object, and it moves exactly what the
	// question named.
	fixedMoveClock(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "go")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, interactiveOptions())
	e.feed("y\n", false)
	if code := e.s.runOperands([]string{src}); code != exitOK {
		t.Fatalf("exit = %d, want 0", code)
	}
	if _, err := lstatPath(src); !os.IsNotExist(err) {
		t.Errorf("the agreed operand is still there (lstat: %v)", err)
	}
	if _, err := lstatPath(filepath.Join(e.dirs.uidPath, "261128112233-go")); err != nil {
		t.Errorf("the object is not in the basket: %v", err)
	}
}

func TestInteractiveAsksOncePerOperandAndConsumesOneLineEach(t *testing.T) {
	// -i over several operands: one question per operand in order, one line of the
	// answer stream per question. rm behaves the same way, and a reader that restarted
	// per operand would move both files from a single "y".
	fixedMoveClock(t)
	dir := t.TempDir()
	first := filepath.Join(dir, "a")
	second := filepath.Join(dir, "b")
	for _, p := range []string{first, second} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := newTestEngine(t, interactiveOptions())
	e.feed("y\nn\n", false)
	if code := e.s.runOperands([]string{first, second}); code != exitOK {
		t.Errorf("exit = %d, want 0", code)
	}
	if _, err := lstatPath(first); !os.IsNotExist(err) {
		t.Errorf("the operand answered y is still there (lstat: %v)", err)
	}
	if _, err := lstatPath(second); err != nil {
		t.Errorf("the operand answered n moved: %v", err)
	}
	want := "trash: remove regular file " + quoteName(first) + "? " +
		"trash: remove regular file " + quoteName(second) + "? "
	if e.errOut.String() != want {
		t.Errorf("stderr = %q, want %q", e.errOut.String(), want)
	}

	// The same pair with answers that are whole words: a reader taking one byte per
	// question would answer the second one with the `e` of `yes` and decline it, so
	// this half is what says the answer is a line, not a byte.
	e2 := newTestEngine(t, interactiveOptions())
	third := filepath.Join(e2.scratch, "c")
	fourth := filepath.Join(e2.scratch, "d")
	for _, p := range []string{third, fourth} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e2.feed("yes\nyes\n", false)
	if code := e2.s.runOperands([]string{third, fourth}); code != exitOK {
		t.Errorf("second run: exit = %d, want 0", code)
	}
	for _, p := range []string{third, fourth} {
		if _, err := lstatPath(p); !os.IsNotExist(err) {
			t.Errorf("second run: %s is still there (lstat: %v): the answer was not read as a line", p, err)
		}
	}
}

func TestWriteProtectedQuestionOnATerminal(t *testing.T) {
	// The FR-13 question at full size: write-protected object + terminal stdin, without
	// -i. This is the shape AC-6 measures with ---presume-input-tty at stage 2.
	fixedMoveClock(t)
	if canWriteAnyFile() {
		t.Skip("root is not asked about write-protected objects (FR-13)")
	}
	dir := t.TempDir()
	src := readOnlyFile(t, dir, "ro", "x")
	e := newTestEngine(t, nil) // interactiveDefault: no -i
	e.feed("n\n", true)

	if code := e.s.runOperands([]string{src}); code != exitOK {
		t.Errorf("exit = %d, want 0", code)
	}
	want := "trash: remove write-protected regular file " + quoteName(src) + "? "
	if e.errOut.String() != want {
		t.Errorf("stderr = %q, want %q", e.errOut.String(), want)
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("the declined operand moved: %v", err)
	}
}

func TestInteractiveMissingOperandIsAnErrorNotAQuestion(t *testing.T) {
	// FR-3 and FR-8 together, over the engine rather than over the parser: -i takes
	// back -f's promise about a name that is not there, and the last of the two wins.
	// Neither case asks a question: there is no object to ask about.
	fixedMoveClock(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "absent")

	for _, tc := range []struct {
		name     string
		argv     []string
		wantCode int
	}{
		{"-f -i", []string{"-f", "-i"}, exitFailure}, // -i was last: a missing operand is an error
		{"-i -f", []string{"-i", "-f"}, exitOK},      // -f was last: it is not
	} {
		o, err := parseArgs(append([]string{}, tc.argv...))
		if err != nil {
			t.Fatalf("%s: parseArgs: %v", tc.name, err)
		}
		o.operands = []string{missing}
		e := newTestEngine(t, o)
		e.feed("y\n", true)
		if code := e.s.runOperands(o.operands); code != tc.wantCode {
			t.Errorf("%s: exit = %d, want %d", tc.name, code, tc.wantCode)
		}
		if strings.Contains(e.errOut.String(), "? ") {
			t.Errorf("%s: stderr = %q, want no question about a name that is not there", tc.name, e.errOut.String())
		}
	}
}

func TestDirectoryWithoutRIsRefusedBeforeAnyQuestion(t *testing.T) {
	// FR-13 states the order: a directory without -r|-d is an error instead of a
	// question, so -i on a directory produces the kernel reason and no question, which
	// is also what rm does (measured: "rm: cannot remove 'e': Is a directory").
	fixedMoveClock(t)
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, interactiveOptions())
	e.feed("y\n", true)
	if code := e.s.runOperands([]string{sub}); code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(e.errOut.String(), "Is a directory") {
		t.Errorf("stderr = %q, want the FR-9 reason", e.errOut.String())
	}
	if strings.Contains(e.errOut.String(), "? ") {
		t.Errorf("stderr = %q, want no question before the refusal", e.errOut.String())
	}
	if _, err := lstatPath(sub); err != nil {
		t.Errorf("the refused directory moved: %v", err)
	}
}

func TestRecursiveQuestionWordsTheDirectory(t *testing.T) {
	// The -r wording of FR-12, through the engine on a real directory: the question is
	// about descending, because a whole subtree is what moves.
	fixedMoveClock(t)
	dir := t.TempDir()
	sub := filepath.Join(dir, "tree")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "leaf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := interactiveOptions()
	o.mark("-r")
	o.recursive = true
	e := newTestEngine(t, o)
	e.feed("n\n", false)
	if code := e.s.runOperands([]string{sub}); code != exitOK {
		t.Fatalf("exit = %d, want 0", code)
	}
	want := "trash: descend into directory " + quoteName(sub) + "? "
	if e.errOut.String() != want {
		t.Errorf("stderr = %q, want %q", e.errOut.String(), want)
	}
	if _, err := lstatPath(sub); err != nil {
		t.Errorf("the declined directory moved: %v", err)
	}
}
