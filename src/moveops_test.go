package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The loop around the engine: which operand produces which exit code, what is written
// where, what stops the run (FR-6, FR-8, FR-11, FR-36, FR-37), and the one behaviour
// that has to be refused until prompts exist (FR-13).

func TestWriteProtectedOperandIsRefusedUntilPromptsExist(t *testing.T) {
	// FR-13 asks before a write-protected object moves. The prompts are substage 1c3,
	// so until then the operand must be refused rather than moved in silence.
	fixedMoveClock(t)
	if os.Geteuid() == 0 {
		t.Skip("root is never asked whether a write-protected file may go (FR-13)")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "ro")
	if err := os.WriteFile(src, []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	_, err := e.s.moveOperand(src)
	if err == nil {
		t.Fatal("a write-protected operand moved without a prompt")
	}
	if !strings.Contains(err.Error(), "not implemented at this build stage") ||
		!strings.Contains(err.Error(), "write-protected") {
		t.Errorf("error = %v, want the build-stage refusal naming FR-13", err)
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("the operand was touched: %v", err)
	}
	if lines := journalLinesOf(t, e.dirs); len(lines) != 0 {
		t.Errorf("journal = %v, want empty", lines)
	}

	// -f asks nothing (FR-8), so with it the same operand moves.
	force := newOptions()
	force.mark("-f")
	force.ignoreMissingFiles = true
	force.interactive = interactiveNever
	e2 := newTestEngine(t, force)
	if _, err := e2.s.moveOperand(src); err != nil {
		t.Fatalf("with -f the write-protected operand must move: %v", err)
	}
}

func TestWriteProtectedSymlinkIsNotAskedAbout(t *testing.T) {
	// FR-13: a symbolic link is never write-protected; the link is what moves and its
	// permission bits gate nothing.
	fixedMoveClock(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "t")
	if err := os.WriteFile(target, []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "l")
	if err := os.Symlink("t", link); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, nil)
	if _, err := e.s.moveOperand(link); err != nil {
		t.Fatalf("moveOperand(symlink to a read-only file) = %v, want it to move", err)
	}
}

func TestOperandLoopExitCodesAndMessages(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	e := newTestEngine(t, nil)

	// FR-36: one operand failing does not stop the others, and the run reports the
	// failure in its exit code.
	code := e.s.runOperands([]string{missing, good})
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if _, err := lstatPath(good); !os.IsNotExist(err) {
		t.Errorf("the operand after a failure was not processed (lstat: %v)", err)
	}
	if !strings.Contains(e.errOut.String(), "cannot move "+quoteName(missing)+": No such file or directory") {
		t.Errorf("stderr = %q, want the FR-6 line for the missing operand", e.errOut.String())
	}

	// A run where everything moves exits 0 and says nothing on stderr.
	next := filepath.Join(dir, "next")
	if err := os.WriteFile(next, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	e2 := newTestEngine(t, nil)
	if code := e2.s.runOperands([]string{next}); code != exitOK {
		t.Errorf("exit = %d, want %d", code, exitOK)
	}
	if e2.errOut.Len() != 0 {
		t.Errorf("stderr = %q, want empty", e2.errOut.String())
	}
}

func TestOperandLoopWithForceIgnoresOnlyWhatIsMissing(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	o := newOptions()
	o.mark("-f")
	o.ignoreMissingFiles = true
	o.interactive = interactiveNever
	e := newTestEngine(t, o)

	// -f over a name that is not there: silence and success (AC-5).
	missing := filepath.Join(dir, "absent")
	if code := e.s.runOperands([]string{missing}); code != exitOK {
		t.Errorf("exit = %d, want %d", code, exitOK)
	}
	if e.errOut.Len() != 0 {
		t.Errorf("stderr = %q, want nothing: -f hides only what is missing", e.errOut.String())
	}

	// -f does not hide a directory without -r|-d (corpus dir-force-no-r).
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if code := e.s.runOperands([]string{sub}); code != exitFailure {
		t.Errorf("exit = %d, want %d for a directory with -f only", code, exitFailure)
	}
	if !strings.Contains(e.errOut.String(), "Is a directory") {
		t.Errorf("stderr = %q, want the kernel reason in the C-library case", e.errOut.String())
	}
}

func TestOperandLoopFailFastStopsAfterTheFirstError(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	o := newOptions()
	o.mark("--fail-fast")
	o.failFast = true
	e := newTestEngine(t, o)
	good := filepath.Join(dir, "kept")
	if err := os.WriteFile(good, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := e.s.runOperands([]string{filepath.Join(dir, "absent"), good})
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if _, err := lstatPath(good); err != nil {
		t.Errorf("--fail-fast did not leave the second operand alone: %v", err)
	}
}

func TestVerboseLineNamesTheOperandAndTheBasketPath(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "a b")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := newOptions()
	o.mark("-v")
	o.verbose = true
	e := newTestEngine(t, o)
	if _, err := e.s.moveOperand(src); err != nil {
		t.Fatal(err)
	}
	want := "trashed " + quoteName(src) + " -> " +
		quoteName(filepath.Join(e.dirs.uidPath, "261128112233-a b")) + "\n"
	if e.out.String() != want {
		t.Errorf("stdout = %q, want %q", e.out.String(), want)
	}

	// A refused operand produces no -v line (FR-11 is about what was trashed).
	dirArg := filepath.Join(dir, "d")
	if err := os.Mkdir(dirArg, 0o755); err != nil {
		t.Fatal(err)
	}
	e2 := newTestEngine(t, o)
	if _, err := e2.s.moveOperand(dirArg); err == nil {
		t.Fatal("a directory without -r|-d moved")
	}
	if e2.out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing for a refused operand", e2.out.String())
	}
}

func TestOperandLoopStopsWhenSignalled(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	for _, p := range []string{first, second} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := newTestEngine(t, nil)
	// The signal itself is covered by TestStopSignalFollowsARealSignal; here the loop
	// is driven with the same predicate so that the order is fixed: the first operand
	// moves, then the stop is seen, and the second one is left alone (FR-37).
	calls := 0
	e.s.stopped = func() bool { calls++; return calls > 1 }
	if code := e.s.runOperands([]string{first, second}); code != exitSignal {
		t.Errorf("exit = %d, want %d", code, exitSignal)
	}
	if _, err := lstatPath(second); err != nil {
		t.Errorf("the operand after the signal was moved: %v", err)
	}
	if _, err := lstatPath(first); !os.IsNotExist(err) {
		t.Errorf("the first operand was not moved before the signal: %v", err)
	}
}
