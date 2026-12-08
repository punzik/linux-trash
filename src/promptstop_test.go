package main

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A stop signal has to reach a question that is waiting for an answer. Before 1c3 the
// program never blocked on input, so FR-37 could be answered by checking between
// operands; with questions it cannot, because a caught signal does not interrupt a
// blocked read.

// pipeStdin is a stdin that only ends when the test says so: reading it blocks, which is
// the state a signal has to break out of.
type pipeStdin struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func newPipeStdin() *pipeStdin {
	r, w := io.Pipe()
	return &pipeStdin{r: r, w: w}
}

func (p *pipeStdin) Read(b []byte) (int, error) { return p.r.Read(b) }

// close releases the reader the test leaves behind: the goroutine that was waiting for
// an answer finishes here rather than when the process exits.
func (p *pipeStdin) close() {
	_ = p.w.Close()
	_ = p.r.Close()
}

// notifiedStderr says when the first bytes of a question have been written, so a test can
// act at the moment the program is waiting instead of by sleeping.
type notifiedStderr struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	once sync.Once
	seen chan struct{}
}

func newNotifiedStderr() *notifiedStderr { return &notifiedStderr{seen: make(chan struct{})} }

func (w *notifiedStderr) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(b)
	w.once.Do(func() { close(w.seen) })
	return n, err
}

func (w *notifiedStderr) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// firedStopped is the same question stopSignal.stopped() asks of its own channel, written
// out so that a test can be the signal instead of killing the test process.
func firedStopped(fired <-chan struct{}) stoppedFunc {
	return func() bool {
		select {
		case <-fired:
			return true
		default:
			return false
		}
	}
}

// runAsking starts a run that asks about victim, waits for the question to appear, and
// hands back the channel the exit code arrives on. The wait is bounded: a question sent
// to a stream nobody reads would otherwise hang the run until the test binary times out,
// which looks like a slow machine and not like the broken wiring it is.
func runAsking(t *testing.T, s *runState, errOut *notifiedStderr, operands []string) chan int {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- s.runOperands(operands) }()
	select {
	case <-errOut.seen:
	case code := <-done:
		t.Fatalf("the run ended before it asked anything: exit=%d, stderr=%q", code, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("no question on stderr within 10s; stderr so far: %q", errOut.String())
	}
	return done
}

func waitForStop(t *testing.T, done chan int, errOut *notifiedStderr) int {
	t.Helper()
	select {
	case code := <-done:
		return code
	case <-time.After(5 * time.Second):
		t.Fatalf("the run is still waiting for an answer after the signal; stderr=%q", errOut.String())
	}
	return exitFailure
}

func TestStopSignalReachesAWaitingQuestion(t *testing.T) {
	// The shape of the case the reviewer measured: the program stands at a question,
	// the user presses Ctrl-C, and what must follow is a stopped run with the object
	// where it was — not a run that waits for a keystroke and then moves it.
	fixedMoveClock(t)
	dir := t.TempDir()
	victim := filepath.Join(dir, "keepme")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	fired := make(chan struct{})
	stdin := newPipeStdin()
	defer stdin.close()
	errOut := newNotifiedStderr()

	s := newRunState(interactiveOptions(), stdin, &bytes.Buffer{}, errOut)
	defer s.close()
	// A basket of its own: without it a run that gets as far as a move writes its
	// journal into the real /tmp/.trash of whoever runs the tests.
	installTestBasket(t, s, dir, dir)
	s.stopped = firedStopped(fired)
	s.prompt.stop = fired

	done := runAsking(t, s, errOut, []string{victim})
	close(fired) // the signal

	if code := waitForStop(t, done, errOut); code != exitSignal {
		t.Errorf("exit = %d, want %d (FR-37)", code, exitSignal)
	}
	if _, err := lstatPath(victim); err != nil {
		t.Errorf("the operand moved after the signal: %v", err)
	}
	if strings.Contains(errOut.String(), "cannot move") {
		t.Errorf("stderr = %q, want no error line for a run stopped by a signal", errOut.String())
	}
}

func TestStopSignalFromARealSignal(t *testing.T) {
	// The other half: the installed handler closes the same channel the questions wait
	// on, so a real SIGINT arriving while a question is open reaches the question too.
	// Without that wiring the read keeps waiting and this test times out.
	fixedMoveClock(t)
	dir := t.TempDir()
	victim := filepath.Join(dir, "keepme")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdin := newPipeStdin()
	defer stdin.close()
	errOut := newNotifiedStderr()
	stop := installStopSignal()
	defer stop.release()

	s := newRunState(interactiveOptions(), stdin, &bytes.Buffer{}, errOut)
	defer s.close()
	installTestBasket(t, s, dir, dir)
	s.stopped = stop.stopped
	s.prompt.stop = stop.fire

	done := runAsking(t, s, errOut, []string{victim})
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}

	if code := waitForStop(t, done, errOut); code != exitSignal {
		t.Errorf("exit = %d, want %d (FR-37)", code, exitSignal)
	}
	if _, err := lstatPath(victim); err != nil {
		t.Errorf("the operand moved after the signal: %v", err)
	}
}

// signalAnswer fires the stop channel and returns the answer in the same read: by the
// time the line reaches answer, the run has been told to stop. That is the shape of an
// answer that was already buffered when Ctrl-C arrived.
type signalAnswer struct {
	fired chan struct{}
	once  sync.Once
}

func newSignalAnswer(fired chan struct{}) *signalAnswer {
	return &signalAnswer{fired: fired}
}

func (a *signalAnswer) Read(p []byte) (int, error) {
	a.once.Do(func() { close(a.fired) })
	return copy(p, "y\n"), nil
}

func TestSignalBeatsAnAnswerThatIsAlreadyBuffered(t *testing.T) {
	// The finding, end to end: an answer delivered together with a signal must not move
	// anything and must end the run with 130, not 0. Which arm of answer's select wins
	// here depends on scheduling, so what this test pins is the wiring — the question,
	// moveOperand, the journal and the exit code. The rule itself is proved
	// deterministically by TestConsentIsRefusedAfterTheSignal.
	fixedMoveClock(t)
	dir := t.TempDir()
	victim := filepath.Join(dir, "keepme")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	fired := make(chan struct{})
	errOut := &bytes.Buffer{}
	s := newRunState(interactiveOptions(), newSignalAnswer(fired), &bytes.Buffer{}, errOut)
	defer s.close()
	basket := installTestBasket(t, s, dir, dir)
	s.stopped = firedStopped(fired)
	s.prompt.stop = fired

	if code := s.runOperands([]string{victim}); code != exitSignal {
		t.Errorf("exit = %d, want %d (FR-37)", code, exitSignal)
	}
	if _, err := lstatPath(victim); err != nil {
		t.Errorf("the operand moved although the signal won: %v", err)
	}
	if lines := journalLinesOf(t, basket); len(lines) != 0 {
		t.Errorf("journal = %v, want nothing recorded for a run stopped by a signal", lines)
	}
	if strings.Contains(errOut.String(), "cannot move") {
		t.Errorf("stderr = %q, want the question and no error line", errOut.String())
	}
}

// alwaysYes keeps answering "y" without ever blocking: the answer of a run whose stdin
// is already buffered when the question is asked.
type alwaysYes struct{}

func (alwaysYes) Read(p []byte) (int, error) { return copy(p, "y\n"), nil }

func TestConsentIsRefusedAfterTheSignal(t *testing.T) {
	// One layer down, where select's coin flip is the whole of the race: with the signal
	// already fired, no answer may be taken as consent. Testing consent rather than
	// answer is what makes the check dependable — answer's select is only guaranteed to
	// see the answer arm once the reader's goroutine has been scheduled, and a test built
	// on that timing would pass with the rule removed.
	fired := make(chan struct{})
	close(fired)
	stopped := &prompter{in: bufio.NewReader(alwaysYes{}), o: newOptions(), stop: fired}
	if stopped.consent(readAnswerLine(stopped.in)) {
		t.Error("an answer was taken as consent although the signal had already fired")
	}

	// The other direction: with no signal, the same line is the answer.
	open := &prompter{in: bufio.NewReader(alwaysYes{}), o: newOptions(), stop: make(chan struct{})}
	if !open.consent(readAnswerLine(open.in)) {
		t.Error("a yes was declined although no signal had arrived")
	}
	if open.consent("n\n") {
		t.Error("a no was taken as consent")
	}
}

func TestAnswerAfterAStopSignalDoesNotMove(t *testing.T) {
	// What the finding was really about: an answer typed after Ctrl-C must not move
	// anything. Two operands, one signal — the second object must not even be asked
	// about, because the run stops at 130 before the next operand.
	fixedMoveClock(t)
	dir := t.TempDir()
	first := filepath.Join(dir, "a")
	second := filepath.Join(dir, "b")
	for _, p := range []string{first, second} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fired := make(chan struct{})
	stdin := newPipeStdin()
	defer stdin.close()
	errOut := newNotifiedStderr()

	s := newRunState(interactiveOptions(), stdin, &bytes.Buffer{}, errOut)
	defer s.close()
	installTestBasket(t, s, dir, dir)
	s.stopped = firedStopped(fired)
	s.prompt.stop = fired

	done := runAsking(t, s, errOut, []string{first, second})
	close(fired)
	// The keystrokes a user might still type after Ctrl-C.
	if _, err := stdin.w.Write([]byte("y\ny\n")); err != nil {
		t.Fatal(err)
	}

	if code := waitForStop(t, done, errOut); code != exitSignal {
		t.Errorf("exit = %d, want %d", code, exitSignal)
	}
	for _, p := range []string{first, second} {
		if _, err := lstatPath(p); err != nil {
			t.Errorf("%s moved after the signal: %v", p, err)
		}
	}
	if got := strings.Count(errOut.String(), "? "); got != 1 {
		t.Errorf("stderr = %q, want exactly one question, the one the signal interrupted", errOut.String())
	}
}

func TestAnswerArrivesThroughTheStopWiredPath(t *testing.T) {
	// The path a real run always takes: removeMode wires the stop channel before the
	// first operand, so an answer is read by a goroutine and the wait selects between
	// the answer and a signal. Every other test here leaves the channel nil and takes
	// the shortcut in answer, which is why this case needs saying: with the answer arm
	// of that select broken — it returns "no" for every answer — the whole suite stays
	// green while the built binary refuses every question, and a run of the binary is
	// the only thing that shows it. The channel here is open and never closed: no
	// signal is coming, and the answer still has to arrive.
	fixedMoveClock(t)
	e := newTestEngine(t, interactiveOptions())
	e.s.prompt.stop = make(chan struct{})
	e.feed("y\n", false)

	src := filepath.Join(e.scratch, "go")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := e.s.runOperands([]string{src}); code != exitOK {
		t.Fatalf("exit = %d, want 0", code)
	}
	if _, err := lstatPath(src); !os.IsNotExist(err) {
		t.Errorf("the answered operand is still there (lstat: %v): the answer was read but not believed",
			err)
	}
	if recs := e.journalRecords(t); len(recs) != 2 || recs[1].State != stateTrashed {
		t.Errorf("journal = %v, want a staged line and the move closed as trashed", recs)
	}
	if want := "trash: remove regular file " + quoteName(src) + "? "; e.errOut.String() != want {
		t.Errorf("stderr = %q, want %q", e.errOut.String(), want)
	}
}

// onceQuestionOptions is the argv of `trash -I a1 a2 a3 a4` as the run sees it: the
// one-time question is due, and four operands are named. The files themselves are not
// needed — the question stands before anything is opened, which is the whole point of
// asking it once.
func onceQuestionOptions() *options {
	o := newOptions()
	o.mark("-I")
	o.promptOnce = true
	o.operands = []string{"a1", "a2", "a3", "a4"}
	return o
}

func TestStopSignalAtTheOnceQuestion(t *testing.T) {
	// FR-37 at the one question that stands before the operand loop. `answer` reports
	// "not yes" for a refusal and for a signal alike, and the check that turns the first
	// of them into exit 0 lives in runOperands — so a build that ends the run here without
	// asking that check exits 0 on Ctrl-C, and the script that pressed it reads its own
	// interrupted run as a success. rm dies of the signal here: `rm -I a1 a2 a3 a4` with a
	// SIGINT at the question leaves all four files and dies with SIGINT itself (exit 130
	// for a shell), while the answer "n" exits 0. Both branches are asserted below, because
	// the fix that makes the first one right is one that can silently make both 130.
	fixedMoveClock(t)
	dir := t.TempDir()
	basketForRun(t, dir)

	runOnceQuestion := func(t *testing.T, fireSignal bool, answered string) (code int, proceeded bool, stderr string) {
		t.Helper()
		fired := make(chan struct{})
		stdin := newPipeStdin()
		defer stdin.close()
		if answered != "" {
			// An answer that is already there: the question is read, not interrupted.
			go func() {
				_, _ = stdin.w.Write([]byte(answered))
				_ = stdin.w.Close()
			}()
		}
		errOut := newNotifiedStderr()

		s := newRunState(onceQuestionOptions(), stdin, &bytes.Buffer{}, errOut)
		defer s.close()
		installTestBasket(t, s, dir, dir)
		s.stopped = firedStopped(fired)
		s.prompt.stop = fired

		done := make(chan int, 1)
		proceed := make(chan bool, 1)
		go func() {
			code, ok := s.onceQuestion()
			proceed <- ok
			done <- code
		}()

		select {
		case <-errOut.seen:
		case <-done:
			t.Fatalf("the run ended before it asked anything: stderr=%q", errOut.String())
		case <-time.After(10 * time.Second):
			t.Fatalf("no -I question within 10s; stderr so far: %q", errOut.String())
		}

		if fireSignal {
			close(fired) // the signal, arriving while the question is open
		}
		select {
		case code := <-done:
			return code, <-proceed, errOut.String()
		case <-time.After(5 * time.Second):
			t.Fatalf("the run is still at the question; stderr=%q", errOut.String())
		}
		return 0, false, ""
	}

	t.Run("signal at the question", func(t *testing.T) {
		code, proceeded, stderr := runOnceQuestion(t, true, "")
		if code != exitSignal {
			t.Errorf("exit = %d, want %d: a signal is not a refusal (FR-37); stderr=%q", code, exitSignal, stderr)
		}
		if proceeded {
			t.Error("the run went on to the operands after a signal")
		}
		if want := "trash: remove 4 arguments? "; stderr != want {
			t.Errorf("stderr = %q, want the question alone, with no error line for a stopped run", stderr)
		}
	})

	// The branch the fix must not break: an answer of "no" is a run that did not happen,
	// and that is exit 0 (FR-13), not 130.
	t.Run("answer no", func(t *testing.T) {
		code, proceeded, stderr := runOnceQuestion(t, false, "n\n")
		if code != exitOK {
			t.Errorf("exit = %d, want %d: a refusal is not a stopped run (FR-13); stderr=%q", code, exitOK, stderr)
		}
		if proceeded {
			t.Error("the run went on to the operands after the answer n")
		}
	})
}

func TestRealSignalAtTheOnceQuestionEndsTheRunWith130(t *testing.T) {
	// The wiring between the installed handler and the one-time question. The test above
	// hands onceQuestion a channel of its own, which is what a unit can do; what remains
	// unproven is that `removeMode` connects the real handler to it at all — a build that
	// forgot one of the two assignments there would pass every test written so far. So
	// this one goes through run with a real SIGINT, the way a user pressing Ctrl-C does.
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

	stdin := newPipeStdin()
	defer stdin.close()
	errOut := newNotifiedStderr()
	done := make(chan int, 1)
	go func() {
		done <- run(append(append([]string{}, "-I"), names...), stdin, &bytes.Buffer{}, errOut)
	}()

	select {
	case <-errOut.seen:
	case code := <-done:
		t.Fatalf("the run ended before it asked anything: exit=%d, stderr=%q", code, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("no -I question within 10s; stderr so far: %q", errOut.String())
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}

	var code int
	select {
	case code = <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("the run is still at the question after a real SIGINT; stderr=%q", errOut.String())
	}
	if code != exitSignal {
		t.Errorf("exit = %d, want %d (FR-37); stderr=%q", code, exitSignal, errOut.String())
	}
	for _, name := range names {
		if _, err := lstatPath(name); err != nil {
			t.Errorf("%s: the operand moved after the signal (%v)", name, err)
		}
	}
	if want := "trash: remove 4 arguments? "; errOut.String() != want {
		t.Errorf("stderr = %q, want the question and no error line", errOut.String())
	}
}
