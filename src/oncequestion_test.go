package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The one-time question of `-I` and `--interactive=once` as a user meets it, through run,
// and the terminal answer that `---presume-input-tty` forges. The wording is pinned in
// TestOnceQuestionText and the per-operand decisions in TestAskDecisions; what is decided
// here is *when* the question is asked, what a refusal leaves behind, and which of the three
// fields the run acts on.
//
// The corpus cases once-one, once-four, once-recursive and write-protected-tty compare these
// same decisions with rm, so the tests below are written to fail on behaviour and not on
// bytes: they count questions and look at the files. The one place bytes are asserted is
// where FR-12 states them, and those assertions say so.

// basketForRun gives this run a basket of its own and returns the path it would get. The
// name has to be unique per *run*, not only per test: the basket lives at the filesystem
// root, while t.TempDir hands every row of a table its own directory under one parent, so a
// name derived from the test alone is already taken by the time the second row runs. The
// last two components of the scratch path name one run and nobody else's. The fixture is the
// one the questions of 1c3 use, plus the uniqueness a table needs.
func basketForRun(t *testing.T, dir string) string {
	t.Helper()
	dir = filepath.Clean(dir)
	name := filepath.Base(filepath.Dir(dir)) + "-" + filepath.Base(dir)
	return testBasketOverride(t, dir, basketNameSafe(name))
}

// basketNameSafe keeps the characters a single directory name may hold; TRASH_DIRNAME
// rejects anything with a slash in it, and a subtest name can carry a space or a comma.
func basketNameSafe(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, s)
}

// onceRun sets up a scratch with n ordinary files and runs argv through it, answering from
// answers. It returns the exit code, what the run wrote to stderr, and the names of the
// files still in place.
func onceRun(t *testing.T, argv []string, n int, answers string) (code int, stderr string, left []string) {
	t.Helper()
	fixedMoveClock(t)
	dir := t.TempDir()
	basketForRun(t, dir)

	names := make([]string, n)
	for i := range names {
		names[i] = string(rune('a'+i)) + ".txt"
		if err := os.WriteFile(filepath.Join(dir, names[i]), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)

	args := make([]string, 0, len(argv)+n)
	args = append(args, argv...)
	args = append(args, names...)

	var out, errOut bytes.Buffer
	code = run(args, strings.NewReader(answers), &out, &errOut)
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty: a question belongs to stderr (FR-12)", out.String())
	}

	for _, name := range names {
		if _, err := lstatPath(name); err == nil {
			left = append(left, name)
		}
	}
	return code, errOut.String(), left
}

func questionsIn(stderr string) int { return strings.Count(stderr, "? ") }

func TestOnceQuestionAskedOnceForMoreThanThreeOperands(t *testing.T) {
	// FR-14 and AC-6: four operands, one question, one answer for all of them. The answer
	// "y" then lets every operand through with no further `-I` question — the per-operand
	// rules stay the ordinary ones (docs/stage2.md §3, measurement 3). The bytes are
	// FR-12's, and this is the case the corpus records as once-four.
	code, stderr, left := onceRun(t, []string{"-I"}, 4, "y\n")
	if code != exitOK {
		t.Errorf("exit = %d, want %d", code, exitOK)
	}
	if want := "trash: remove 4 arguments? "; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if got := questionsIn(stderr); got != 1 {
		t.Errorf("questions = %d in %q, want exactly 1", got, stderr)
	}
	if len(left) != 0 {
		t.Errorf("still present: %v, want every operand moved after yes", left)
	}
}

func TestOnceQuestionRefusalTakesNothingAndIsNotAFailure(t *testing.T) {
	// The answer is EOF, which is "no". AC-6: exit 0 and not one operand touched — the run
	// that was asked for did not happen, and that is a refusal, not an error (FR-13). A
	// build that read the question as a per-operand one would either move everything or
	// print four questions here.
	code, stderr, left := onceRun(t, []string{"-I"}, 4, "")
	if code != exitOK {
		t.Errorf("exit = %d, want %d: a refusal is not a failure (FR-13)", code, exitOK)
	}
	if got := questionsIn(stderr); got != 1 {
		t.Errorf("questions = %d in %q, want exactly 1", got, stderr)
	}
	if len(left) != 4 {
		t.Errorf("still present: %v, want all four operands untouched", left)
	}
}

func TestOnceQuestionCondition(t *testing.T) {
	// FR-14's condition, measured operand by operand: recursive, or strictly more than
	// three operands. Three is not "more than three", so it asks nothing; `-r` asks about a
	// single operand because the recursion, not the count, is what `-I` guards. `-I -f` asks
	// nothing because `-f` clears prompt_once (§2.3).
	for _, tc := range []struct {
		name        string
		argv        []string
		operands    int
		wantAskOnce bool
	}{
		{"one operand", []string{"-I"}, 1, false},
		{"three operands", []string{"-I"}, 3, false},
		{"four operands", []string{"-I"}, 4, true},
		{"one operand, recursive", []string{"-I", "-r"}, 1, true},
		{"three operands, recursive", []string{"-I", "-r"}, 3, true},
		{"four operands, --interactive=once", []string{"--interactive=once"}, 4, true},
		{"three, --interactive=once, recursive", []string{"--interactive=once", "-r"}, 3, true},
		{"four, -f last", []string{"-I", "-f"}, 4, false},
		{"four, -I last", []string{"-f", "-I"}, 4, true},
		{"four, --interactive=never last", []string{"-I", "--interactive=never"}, 4, false},
	} {
		code, stderr, left := onceRun(t, tc.argv, tc.operands, "y\n")
		if code != exitOK {
			t.Errorf("%s: exit = %d, want %d; stderr=%q", tc.name, code, exitOK, stderr)
		}
		// Counted from the wording of the one-time question, not from the files: with -r a
		// plain file moves either way, so "did it move" cannot tell the two apart.
		asked := strings.Contains(stderr, "remove ") && strings.Contains(stderr, "argument")
		if asked != tc.wantAskOnce {
			t.Errorf("%s: -I question asked = %v, want %v; stderr=%q", tc.name, asked, tc.wantAskOnce, stderr)
		}
		if len(left) != 0 {
			t.Errorf("%s: still present %v, want the answered operands moved", tc.name, left)
		}
	}
}

func TestOnceQuestionRecursionIsInTheWording(t *testing.T) {
	// Both shapes AC-6 names: `remove 1 argument recursively? ` and the plural one for
	// four. The clause follows the count, and the count decides the ending — measured off
	// rm, and the corpus pins the plural form as once-recursive.
	for _, tc := range []struct {
		operands int
		want     string
	}{
		{1, "trash: remove 1 argument recursively? "},
		{4, "trash: remove 4 arguments recursively? "},
	} {
		code, stderr, _ := onceRun(t, []string{"-I", "-r"}, tc.operands, "y\n")
		if code != exitOK {
			t.Errorf("%d operands: exit = %d, want %d", tc.operands, code, exitOK)
		}
		if stderr != tc.want {
			t.Errorf("%d operands: stderr = %q, want %q", tc.operands, stderr, tc.want)
		}
	}
}

func TestMissingOperandIsAnsweredBeforeTheOnceQuestion(t *testing.T) {
	// docs/stage2.md §3 measurement 2: `trash -I -r` with no operands answers
	// `missing operand`. rm checks for operands before it asks (rm.c, lines 355-361 against
	// 378), and asking first would print `remove 0 arguments? ` to nobody.
	code, stderr, _ := onceRun(t, []string{"-I", "-r"}, 0, "y\n")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.HasPrefix(stderr, "trash: missing operand\n") {
		t.Errorf("stderr = %q, want the missing-operand line first", stderr)
	}
	if questionsIn(stderr) != 0 {
		t.Errorf("stderr = %q, want no question about an empty list", stderr)
	}
}

func TestOnceQuestionIsPrintedWithoutATerminal(t *testing.T) {
	// This question is not gated on a terminal the way the write-protected one is: rm
	// prints it and then reads whatever stdin holds. The corpus records it — once-four was
	// recorded with stdin on /dev/null and its golden stderr *is* the question. A build
	// that reused FR-13's terminal test here would print nothing at all, and a declined
	// run would look exactly like a successful one.
	if p := newPrompter(&options{promptOnce: true}, strings.NewReader(""), &bytes.Buffer{}); p.tty {
		t.Skip("stdin reports a terminal: this test is about a run without one")
	}
	code, stderr, left := onceRun(t, []string{"-I"}, 4, "")
	if code != exitOK || len(left) != 4 {
		t.Fatalf("exit = %d, left = %v, want 0 and all four", code, left)
	}
	if questionsIn(stderr) != 1 {
		t.Errorf("stderr = %q, want the question even with no terminal to answer it", stderr)
	}
}

func TestPresumeInputTTYAsksTheWriteProtectedQuestion(t *testing.T) {
	// AC-6's first clause, in both directions. Without the option a read-only file in a
	// run with no terminal is moved without a word — FR-13's other half, which AC-6 names
	// too; with it, the question is asked, `y` moves the file and EOF does not, and the
	// refusal exits 0.
	if canWriteAnyFile() {
		t.Skip("running as root: nothing is write-protected (FR-13)")
	}
	for _, tc := range []struct {
		name      string
		argv      []string
		answer    string
		wantAsk   bool
		wantMoved bool
	}{
		{"presumed terminal, yes", []string{"---presume-input-tty"}, "y\n", true, true},
		{"presumed terminal, EOF", []string{"---presume-input-tty"}, "", true, false},
		{"no terminal at all", nil, "", false, true},
		{"never outranks the presumption", []string{"---presume-input-tty", "--interactive=never"}, "y\n", false, true},
		{"-i needs no terminal", []string{"-i"}, "y\n", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixedMoveClock(t)
			dir := t.TempDir()
			basketForRun(t, dir)
			victim := readOnlyFile(t, dir, "x", "x")

			var out, errOut bytes.Buffer
			code := run(append(append([]string{}, tc.argv...), victim), strings.NewReader(tc.answer), &out, &errOut)

			_, err := lstatPath(victim)
			if moved := os.IsNotExist(err); moved != tc.wantMoved {
				t.Errorf("moved = %v, want %v (stderr=%q)", moved, tc.wantMoved, errOut.String())
			}
			asked := strings.Contains(errOut.String(), "? ")
			if asked != tc.wantAsk {
				t.Errorf("asked = %v, want %v; stderr=%q", asked, tc.wantAsk, errOut.String())
			}
			if tc.wantAsk {
				// The bytes FR-12 gives this question, and the golden shape of the
				// corpus case write-protected-tty.
				want := "trash: remove write-protected regular file " + quoteName(victim) + "? "
				if errOut.String() != want {
					t.Errorf("stderr = %q, want %q", errOut.String(), want)
				}
			}
			if code != exitOK {
				t.Errorf("exit = %d, want %d; stderr=%q", code, exitOK, errOut.String())
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want empty (FR-12)", out.String())
			}
		})
	}
}

func TestInteractiveYesAsksAboutAWritableFile(t *testing.T) {
	// AC-6's last clause: `--interactive=yes` ≡ `-i`. A writable file in a run with no
	// terminal is the shape where only the always mode asks, so the three spellings of
	// always have to print the same question for it.
	for _, argv := range [][]string{{"--interactive=yes"}, {"--interactive=always"}, {"-i"}} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			fixedMoveClock(t)
			dir := t.TempDir()
			basketForRun(t, dir)
			path := filepath.Join(dir, "f")
			if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}

			var out, errOut bytes.Buffer
			code := run(append(append([]string{}, argv...), path), strings.NewReader("y\n"), &out, &errOut)
			if code != exitOK {
				t.Errorf("exit = %d, want %d; stderr=%q", code, exitOK, errOut.String())
			}
			want := "trash: remove regular file " + quoteName(path) + "? "
			if errOut.String() != want {
				t.Errorf("stderr = %q, want %q", errOut.String(), want)
			}
			if _, err := lstatPath(path); !os.IsNotExist(err) {
				t.Errorf("answered y and the file is still there (lstat: %v)", err)
			}
		})
	}
}

func TestOnceQuestionThatCannotBePrintedStopsTheRun(t *testing.T) {
	// X-21, the one-time question. A question that could not be written was not asked,
	// and an answer that arrives afterwards is not an answer to it: the run refuses
	// rather than going on. rm goes on here — it reads the "y" from stdin and removes the
	// files — and §11 allows that difference for exactly this situation, the same row the
	// per-operand question follows (TestQuestionWriteFailureIsReported). The three ways to
	// get this branch wrong are all visible here: going on after the failed question,
	// staying silent about it, or exiting 0 as if the user had declined.
	fixedMoveClock(t)
	dir := t.TempDir()
	basketName := basketForRun(t, dir)

	names := []string{"a1", "a2", "a3", "a4"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)

	var out bytes.Buffer
	code := run(append(append([]string{}, "-I"), names...), strings.NewReader("y\n"), &out, failingWriter{})
	if code != exitFailure {
		t.Errorf("exit = %d, want %d: a question nobody saw is not a run that happened", code, exitFailure)
	}
	for _, name := range names {
		if _, err := lstatPath(name); err != nil {
			t.Errorf("%s moved after a question that could not be printed", name)
		}
	}
	// The basket is the proof that nothing was reached: not created at all.
	if _, err := os.Stat(basketName); !os.IsNotExist(err) {
		t.Errorf("basket %s exists: the run got past the question it could not print", basketName)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty (FR-12)", out.String())
	}
}

// firstWriteFails is a stderr whose first write fails and whose later ones work. A `-I`
// run prints the question before anything else, so this is exactly the shape of the case:
// the question could not be written, and the report about it can be. Without the working
// half the test could not tell "the run refused" from "the run refused and said nothing".
type firstWriteFails struct {
	seen bool
	buf  bytes.Buffer
}

func (w *firstWriteFails) Write(p []byte) (int, error) {
	if !w.seen {
		w.seen = true
		return 0, errors.New("stderr is closed")
	}
	return w.buf.Write(p)
}

func TestUnprintableOnceQuestionIsReported(t *testing.T) {
	// The half of X-21 that the failing-writer test above cannot see: the run has to say
	// that it stopped, not stop quietly. The bytes are diagf's ordinary form of the write
	// error, so what is pinned here is that a line exists and names the reason.
	fixedMoveClock(t)
	dir := t.TempDir()
	basketForRun(t, dir)

	names := []string{"a1", "a2", "a3", "a4"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)

	errOut := &firstWriteFails{}
	var out bytes.Buffer
	code := run(append(append([]string{}, "-I"), names...), strings.NewReader("y\n"), &out, errOut)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if got := errOut.buf.String(); !strings.Contains(got, "stderr is closed") {
		t.Errorf("stderr = %q, want the write error named: a silent refusal reads like a decline", got)
	}
	for _, name := range names {
		if _, err := lstatPath(name); err != nil {
			t.Errorf("%s moved after a question that could not be printed", name)
		}
	}
}
