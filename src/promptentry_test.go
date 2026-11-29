package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The questions of 1c3 as a user reaches them: through run, which parses the arguments,
// builds the run state and hands the prompter its stdin, its stderr and its stop channel.
// Every other test of the questions builds a runState by hand and states those three
// itself, so none of them can see a mistake made where they are chosen. These two tests
// drive the entry point, which is the only place that decides them.

// entryTestBasket points the run at a basket of its own. At this level there is no
// fixture to install — removeMode opens the destination it would really open — so the
// name comes from the §6 override and the directory it produces is removed with the test.
// Without this the run writes its journal into the real /tmp/.trash of whoever runs the
// tests, which is what installTestBasket prevents one level down. The name carries the
// pid: it lives at the root of a real filesystem, where two suites run at once by anyone
// who runs the tests in parallel or runs the mutations of the review report side by side.
func entryTestBasket(t *testing.T, dir string) string {
	t.Helper()
	root, err := fsRootOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	name := "trash-entry-test-" + strconv.Itoa(os.Getpid())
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

// The decisions about a question that are made at one call site, in removeMode: the
// answers come from the stdin the run was given, the question goes to the stderr it was
// given, and one question spends one line of the answer stream. Below the entry point
// these are stated by the fixtures, so a wrong argument is invisible there: with the
// stdin dropped every question is declined and the run still reports success; with the
// question sent to stdout the user gets a prompt that `> out` swallows; with a reader
// that takes a second line the operands after the first are left behind. Which descriptor
// FR-13 calls a terminal is a separate decision, pinned in
// TestPrompterTakesTheTerminalFromItsOwnStdin.
func TestRemoveModeWiresTheQuestionsToItsOwnStreams(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	basketPath := entryTestBasket(t, dir)
	first := filepath.Join(dir, "a")
	second := filepath.Join(dir, "b")
	for _, p := range []string{first, second} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var out, errOut bytes.Buffer
	if code := run([]string{"-i", first, second}, strings.NewReader("y\ny\n"), &out, &errOut); code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr=%q", code, exitOK, errOut.String())
	}

	wantErr := "trash: remove regular file " + quoteName(first) + "? " +
		"trash: remove regular file " + quoteName(second) + "? "
	if errOut.String() != wantErr {
		t.Errorf("stderr = %q, want %q", errOut.String(), wantErr)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing: the question belongs to stderr alone (FR-12)", out.String())
	}
	for _, p := range []string{first, second} {
		if _, err := lstatPath(p); !os.IsNotExist(err) {
			t.Errorf("%s was answered y and is still there (lstat: %v)", p, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(basketPath, strconv.Itoa(os.Getuid())))
	if err != nil {
		t.Fatalf("the agreed operands have no basket: %v", err)
	}
	var objects []string
	for _, e := range entries {
		if e.Name() != indexName {
			objects = append(objects, e.Name())
		}
	}
	if len(objects) != 2 {
		t.Errorf("basket holds %v, want the two agreed operands", objects)
	}
}

func TestRemoveModeLetsASignalStopAWaitingQuestion(t *testing.T) {
	// The stop channel is wired at the same call site. The handler and the question are
	// each tested with a channel the test supplies, so nothing else checks that the
	// program's own handler is the one the questions wait on. Without that wiring a
	// caught SIGINT leaves the blocked read waiting: the run takes the answer typed after
	// Ctrl-C and moves the object the user had stopped asking about.
	fixedMoveClock(t)
	dir := t.TempDir()
	basketPath := entryTestBasket(t, dir)
	victim := filepath.Join(dir, "keepme")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdin := newPipeStdin()
	defer stdin.close()
	errOut := newNotifiedStderr()

	done := make(chan int, 1)
	go func() {
		done <- run([]string{"-i", victim}, stdin, &bytes.Buffer{}, errOut)
	}()
	select {
	case <-errOut.seen:
	case code := <-done:
		t.Fatalf("the run ended before it asked anything: exit=%d, stderr=%q", code, errOut.String())
	case <-time.After(10 * time.Second):
		// Without this deadline a question sent to a stream nobody reads hangs the run for
		// the ten-minute test binary timeout, which reads as a slow machine and not as the
		// broken wiring it is.
		t.Fatal("no question on stderr within 10s; stderr so far: " + errOut.String())
	}

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}

	if code := waitForStop(t, done, errOut); code != exitSignal {
		t.Errorf("exit = %d, want %d (FR-37)", code, exitSignal)
	}
	if _, err := lstatPath(victim); err != nil {
		t.Errorf("the operand moved after the signal: %v", err)
	}
	if strings.Contains(errOut.String(), "cannot move") {
		t.Errorf("stderr = %q, want no error line for a run stopped by a signal", errOut.String())
	}

	// The answer the user might still type after the keystroke. The run is over by now,
	// and what it must not do is come back for an answer it was no longer waiting for:
	// consent that arrives after the stop consents to nothing.
	if _, err := stdin.w.Write([]byte("y\n")); err != nil {
		t.Fatalf("writing the late answer: %v", err)
	}
	if _, err := lstatPath(victim); err != nil {
		t.Errorf("the operand moved after an answer that arrived past the signal: %v", err)
	}
	if _, err := lstatPath(filepath.Join(basketPath, strconv.Itoa(os.Getuid()))); !os.IsNotExist(err) {
		t.Errorf("a stopped run left a basket behind: %v", err)
	}
}
