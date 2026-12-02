package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The questions of FR-12 and FR-13: what is asked, where the question is printed, what
// counts as an answer, and what a "no" costs. The engine tests drive the same code
// through moveOperand; the tests here aim at the decisions themselves, because an engine
// cannot tell a question that was worded wrongly from one that was never asked.

// feed points the run's questions at canned answers and says whether stdin is a
// terminal. Both are facts outside the program: the answers arrive from a keyboard or a
// pipe, and whether a descriptor is a terminal is the kernel's opinion. So a test states
// them, while isTerminal is checked against real descriptors separately.
func (e *testEngine) feed(answers string, tty bool) {
	e.s.prompt.in = bufio.NewReader(strings.NewReader(answers))
	e.s.prompt.tty = tty
}

// readOnlyFile makes a file its owner cannot write, which is the state FR-13 asks about.
func readOnlyFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// chmod rather than the mode of WriteFile: the umask would eat bits from it, and
	// "write-protected" has to mean the same thing whatever the caller's umask is.
	if err := syscall.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	return path
}

// askOf runs one question through the prompter and reports both halves of the result:
// whether the move was permitted, and whether a question was printed at all. The second
// one is read from stderr rather than from the return value on purpose — a question
// answered "y" also permits the move, so the return value alone cannot distinguish
// "nothing to ask" from "asked and agreed", which is the distinction FR-13 is about.
func askOf(o *options, path string, tty bool, answers string) (asked, proceed bool, stderr string, err error) {
	ref, err := checkOperand(path, newFSView(), checkPolicy{})
	if err != nil {
		return false, false, "", err
	}
	defer ref.close()

	out := &bytes.Buffer{}
	p := newPrompter(o, strings.NewReader(answers), out)
	p.tty = tty
	proceed, err = p.ask(&ref)
	return out.Len() > 0, proceed, out.String(), err
}

func TestAnswerIsTheFirstByteOfOneLine(t *testing.T) {
	// A-3 and gnulib's yesno as rm uses it, measured against rm 9.11 on 2026-11-28:
	// the first byte decides, one line is consumed per question, leading blanks are
	// not skipped, and nothing typed at all is a refusal.
	for _, tc := range []struct {
		answer string
		want   bool
	}{
		{"y\n", true},
		{"Y\n", true},
		{"yes\n", true},
		{"YES\n", true},
		{"y", true},        // the line ends at EOF: rm answers anyway
		{"ytrash\n", true}, // only the first byte is read
		{"y\r\n", true},
		{"n\n", false},
		{"N\n", false},
		{" y\n", false},  // leading space is not skipped
		{"\ty\n", false}, // neither is a tab
		{"\n", false},
		{"", false},          // EOF with nothing typed
		{"junk\ny\n", false}, // the first line is the answer to this question
	} {
		if got := yesno(bufio.NewReader(strings.NewReader(tc.answer))); got != tc.want {
			t.Errorf("yesno(%q) = %v, want %v", tc.answer, got, tc.want)
		}
	}
}

func TestOneLinePerQuestion(t *testing.T) {
	// The answers arrive through one reader for the whole run: with "y\nn\n" the first
	// question is answered yes and the second reads the second line. A reader built per
	// question would answer both of them from the same "y".
	in := bufio.NewReader(strings.NewReader("y\nn\n"))
	if !yesno(in) {
		t.Fatal("first question: got no, want yes")
	}
	if yesno(in) {
		t.Fatal("second question: got yes, want the answer of the second line")
	}
	if yesno(in) {
		t.Fatal("third question: got yes, want EOF to be a refusal")
	}
}

func TestQuestionGoesToStderrWithoutANewline(t *testing.T) {
	// FR-12: the question is printed to stderr and the answer is typed on the same
	// line, so there is no newline after it. diagf always appends one, which is why the
	// question is not written by it.
	errOut := &bytes.Buffer{}
	p := newPrompter(newOptions(), strings.NewReader("y\n"), errOut)
	ok, err := p.question("remove regular file 'f'")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("the answer y was not read as consent")
	}
	if want := "trash: remove regular file 'f'? "; errOut.String() != want {
		t.Errorf("stderr = %q, want exactly %q", errOut.String(), want)
	}
}

func TestQuestionWriteFailureIsReported(t *testing.T) {
	// A question that cannot be printed was not asked, and the run must not read an
	// answer for it as though it had been: the operand counts as an error instead.
	p := newPrompter(newOptions(), strings.NewReader("y\n"), failingWriter{})
	ok, err := p.question("remove regular file 'f'")
	if err == nil {
		t.Fatal("question() succeeded with a stderr that fails")
	}
	if ok {
		t.Error("a question that was not printed must not authorise the move")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stderr is closed") }

func TestPromptTypeNameFollowsRM(t *testing.T) {
	// The words FR-12 puts in %s: rm's file_type, not the journal's type names. Size
	// matters here, because an empty regular file has its own words.
	for _, tc := range []struct {
		mode uint32
		size int64
		want string
	}{
		{syscall.S_IFREG | 0o644, 1, "regular file"},
		{syscall.S_IFREG | 0o644, 0, "regular empty file"},
		{syscall.S_IFDIR | 0o755, 0, "directory"},
		{syscall.S_IFLNK | 0o777, 3, "symbolic link"},
		{syscall.S_IFIFO | 0o644, 0, "fifo"},
		{syscall.S_IFSOCK | 0o644, 0, "socket"},
		{syscall.S_IFCHR | 0o644, 0, "character special file"},
		{syscall.S_IFBLK | 0o644, 0, "block special file"},
		{0o1234, 0, "special file"}, // a mode no lstat answers with: not called "regular file"
	} {
		st := syscall.Stat_t{Mode: tc.mode, Size: tc.size}
		if got := promptTypeName(&st); got != tc.want {
			t.Errorf("promptTypeName(mode %#o, size %d) = %q, want %q", tc.mode, tc.size, got, tc.want)
		}
	}
}

func TestPromptTextWording(t *testing.T) {
	// The whole question text for each shape FR-12 lists. quoteName is what puts the
	// operand into it, so a name with a quote in it is part of the table: the question
	// quotes names the way the rest of the program does (FR-10).
	dirOptions := func(recursive, emptyOnly bool) *options {
		o := newOptions()
		o.recursive = recursive
		o.removeEmptyDirectories = emptyOnly
		return o
	}
	newRef := func(arg string, mode uint32, size int64) *operandRef {
		return &operandRef{arg: arg, st: syscall.Stat_t{Mode: mode, Size: size}}
	}

	for _, tc := range []struct {
		name      string
		ref       *operandRef
		o         *options
		protected bool
		want      string
	}{
		{"file", newRef("f", syscall.S_IFREG|0o644, 1), dirOptions(false, false), false, "remove regular file 'f'"},
		{"empty file", newRef("e", syscall.S_IFREG|0o644, 0), dirOptions(false, false), false, "remove regular empty file 'e'"},
		{"protected file", newRef("f", syscall.S_IFREG|0o644, 1), dirOptions(false, false), true, "remove write-protected regular file 'f'"},
		{"symlink", newRef("l", syscall.S_IFLNK|0o777, 3), dirOptions(false, false), false, "remove symbolic link 'l'"},
		{"fifo", newRef("p", syscall.S_IFIFO|0o644, 0), dirOptions(false, false), false, "remove fifo 'p'"},
		{"socket", newRef("s", syscall.S_IFSOCK|0o644, 0), dirOptions(false, false), false, "remove socket 's'"},
		{"dir with -r", newRef("d", syscall.S_IFDIR|0o755, 0), dirOptions(true, false), false, "descend into directory 'd'"},
		{"protected dir with -r", newRef("d", syscall.S_IFDIR|0o755, 0), dirOptions(true, false), true, "descend into write-protected directory 'd'"},
		{"empty dir with -d", newRef("d", syscall.S_IFDIR|0o755, 0), dirOptions(false, true), false, "remove directory 'd'"},
		{"protected dir with -d", newRef("d", syscall.S_IFDIR|0o755, 0), dirOptions(false, true), true, "remove write-protected directory 'd'"},
		{"quoted name", newRef("it's", syscall.S_IFREG|0o644, 1), dirOptions(false, false), false, `remove regular file "it's"`},
	} {
		if got := promptText(tc.ref, tc.o, tc.protected); got != tc.want {
			t.Errorf("%s: promptText = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestIsTerminalOnRealDescriptors(t *testing.T) {
	// isTerminal is the isatty(3) test: TCGETS succeeds, so the descriptor is a
	// terminal. The master side of a pty is the positive case that needs no controlling
	// terminal for this process. /dev/null is the negative that matters most, because it
	// is what `trash f < /dev/null` puts on stdin, and it is a character device — which
	// is exactly why testing the mode bits is not an isatty.
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/dev/ptmx", true},
		{"/dev/null", false},
		{"/dev/zero", false},
	} {
		f, err := os.OpenFile(tc.path, os.O_RDWR, 0)
		if err != nil {
			t.Skipf("cannot open %s in this environment: %v", tc.path, err)
		}
		if got := isTerminal(int(f.Fd())); got != tc.want {
			t.Errorf("isTerminal(%s) = %v, want %v", tc.path, got, tc.want)
		}
		f.Close()
	}

	// A pipe, a regular file and numbers that are not open are not terminals either.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	if isTerminal(int(pr.Fd())) {
		t.Error("isTerminal(pipe) = true, want false")
	}

	reg := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(reg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(reg)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminal(int(f.Fd())) {
		t.Error("isTerminal(regular file) = true, want false")
	}
	if isTerminal(-1) {
		t.Error("isTerminal(-1) = true, want false: a closed descriptor is not a terminal")
	}
	if isTerminal(99999) {
		t.Error("isTerminal(99999) = true, want false: an unopened descriptor is not a terminal")
	}
}

func TestStdinIsTTYOnlyForADescriptor(t *testing.T) {
	// A stream that is not a descriptor cannot be a terminal. That is what makes an
	// answer-less run answer "no" instead of waiting for somebody who is not there.
	if stdinIsTTY(strings.NewReader("y\n")) {
		t.Error("stdinIsTTY(a string) = true, want false")
	}
	if stdinIsTTY(nil) {
		t.Error("stdinIsTTY(nil) = true, want false")
	}
	f, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if stdinIsTTY(f) {
		t.Error("stdinIsTTY(/dev/null) = true, want false")
	}
}

func TestPrompterTakesTheTerminalFromItsOwnStdin(t *testing.T) {
	// What the prompter believes about the terminal has to come from the stream it reads
	// answers from, and that is a fact about a descriptor, not about a field a test can
	// set. The positive case is the master side of a pty — a terminal for isatty(3), the
	// same fixture TestIsTerminalOnRealDescriptors uses, and it needs no controlling
	// terminal for this process. Both directions matter: a prompter that reports no
	// terminal never asks the FR-13 question and moves a write-protected object nobody
	// consented to, and one that reports a terminal it cannot read stands at a question
	// nobody can answer.
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("cannot open a pty in this environment: %v", err)
	}
	defer master.Close()
	if !isTerminal(int(master.Fd())) {
		t.Skip("/dev/ptmx is not a terminal here")
	}
	if p := newPrompter(newOptions(), master, &bytes.Buffer{}); !p.tty {
		t.Error("a prompter reading a pty reports no terminal: FR-13 would never ask (FR-13)")
	}

	quiet, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.Close()
	if p := newPrompter(newOptions(), quiet, &bytes.Buffer{}); p.tty {
		t.Error("a prompter reading /dev/null reports a terminal: it would wait for an answer " +
			"nobody can type (FR-13)")
	}
}

func TestAskDecisions(t *testing.T) {
	// FR-13 as a table. The rule reads the interactive mode and the pair
	// (write-protected, terminal); the object's kind changes only the wording, which is
	// the table above. Answers are "y" so that a question never blocks the move it
	// permits.
	if canWriteAnyFile() {
		t.Skip("running as root: nothing is write-protected (FR-13)")
	}
	dir := t.TempDir()
	writable := filepath.Join(dir, "w")
	if err := os.WriteFile(writable, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	protected := readOnlyFile(t, dir, "p", "x")

	for _, tc := range []struct {
		mode       interactiveMode
		tty        bool
		path       string
		wantAsked  bool
		promptOnce bool // -I / --interactive=once: the one-time question
	}{
		// Without -i the question needs both halves of FR-13 at once.
		{interactiveDefault, true, protected, true, false},
		{interactiveDefault, false, protected, false, false},
		{interactiveDefault, true, writable, false, false},
		{interactiveDefault, false, writable, false, false},
		// -i asks about every operand, and the terminal is not one of its conditions.
		{interactiveAlways, true, protected, true, false},
		{interactiveAlways, false, protected, true, false},
		{interactiveAlways, true, writable, true, false},
		{interactiveAlways, false, writable, true, false},
		// -I leaves the per-operand decisions exactly as they are: what it adds is the
		// one-time question, asked once before the loop (FR-14), not a per-operand one.
		// The three rows below are the three rows of the default mode with promptOnce on,
		// and they ask what the default rows ask — that is the whole claim, and it is what
		// the table would miss if -I were allowed to reach ask() with a mode of its own.
		{interactiveDefault, true, protected, true, true},
		{interactiveDefault, false, protected, false, true},
		{interactiveDefault, true, writable, false, true},
		// -f asks nothing (FR-8, FR-13), not even about a write-protected object on a
		// terminal: that is how a script moves a read-only file.
		{interactiveNever, true, protected, false, false},
		{interactiveNever, true, writable, false, false},
	} {
		o := newOptions()
		o.interactive = tc.mode
		o.promptOnce = tc.promptOnce
		asked, proceed, stderr, err := askOf(o, tc.path, tc.tty, "y\n")
		if err != nil {
			t.Fatalf("mode=%v tty=%v %s: ask: %v", tc.mode, tc.tty, tc.path, err)
		}
		if asked != tc.wantAsked {
			t.Errorf("mode=%v tty=%v %s: asked=%v (%q), want %v",
				tc.mode, tc.tty, filepath.Base(tc.path), asked, stderr, tc.wantAsked)
		}
		if !proceed {
			t.Errorf("mode=%v tty=%v %s: the move was not permitted although the answer was y",
				tc.mode, tc.tty, filepath.Base(tc.path))
		}
	}
}
