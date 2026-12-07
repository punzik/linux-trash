// Command trash is an rm-compatible tool that moves files into a per-filesystem
// trash directory instead of unlinking them: an operand is classified by lstat,
// checked (filesystem root, pseudo-filesystems, baskets, mounted subtrees) and moved
// by one renameat2(RENAME_NOREPLACE) into <fs-root>/.trash/<uid>/, with the original
// path recorded in that directory's index.jsonl. Nothing is deleted except by
// --purge and --fsck --compact, which later stages add.
//
// The specification is docs/requirements.md (Approved): requirements FR-*, NFR-*,
// acceptance criteria AC-*, deviations from rm in §11. An option whose behaviour this
// build does not have is refused with an explicit error rather than accepted and
// ignored (FR-30, NFR-4), and --help names the ones that are not built yet.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// mountinfoPath is the mount table the engine reads for FR-20 and FR-29.
// TRASH_MOUNTINFO points it at a synthetic table in tests (§6); production uses
// the kernel's table. The consumed-by note: the resolver of substage 1b/1c calls
// it, there is no other reader.
func mountinfoPath() string {
	if p := os.Getenv("TRASH_MOUNTINFO"); p != "" {
		return p
	}
	return "/proc/self/mountinfo"
}

// trashTime is the clock used for the timestamp in trash names (FR-31). It is the
// only mutable global in the program (NFR-9), so the fixed-clock test of AC-13
// replaces exactly one thing.
var trashTime = func() time.Time { return time.Now().UTC() }

// modeFunc runs one operation mode and returns the exit code.
type modeFunc func(o *options, stdin io.Reader, stdout, stderr io.Writer) int

// modes maps an operation mode to its implementation. Modes are registered as
// their stages land; an unregistered mode is reported as not implemented
// (FR-1, FR-2). The basket modes (--list, --restore, --purge, --fsck, --init) are
// stage 3 and stay unregistered until then.
var modes = map[mode]modeFunc{
	modeRemove: removeMode,
	// 3a adds the first mode that is not a removal. The rest of the table fills in as
	// the sub-stages land, and an unlisted mode keeps refusing with errNotImplemented —
	// that refusal is what --help promises, so the map and the note in --help are the
	// same fact (pendingOptions reads implementedOptions, and the two must agree).
	modeList: listMode,
	// 3b adds the first mode that writes at a path the journal named. It is registered
	// here and in implementedOptions at the same moment, because --help's note and the
	// mode's absence are the same fact told twice.
	modeRestore: restoreMode,
	// 3c adds the first mode that removes. It is registered here and in implementedOptions
	// at the same moment, and the destructive call it reaches is in purgeops.go alone.
	modePurge: purgeMode,
	// 3d adds the mode that owns the journal: the check of FR-56 and, with --compact,
	// the rewrite of FR-45. It is registered here and in implementedOptions at the same
	// moment, and the rewrite it reaches is in fsckops.go alone.
	modeFSCK: fsckMode,
	// 3e adds the last mode of stage 3: the one that prepares the basket instead of
	// using it (FR-57). With it every option this build parses is implemented, and the
	// refusal below and the note in --help keep the shape they were built with — the
	// safety net for the stages that parse more than they run.
	modeInit: initMode,
}

// removeMode is the operand loop of the rm-compatible mode (FR-1, FR-36, FR-37).
func removeMode(o *options, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(o.operands) == 0 {
		// FR-7 with the corpus-verified exception: -f with no operands is not an
		// error (AC-5).
		if o.ignoreMissingFiles {
			return exitOK
		}
		diagf(stderr, "missing operand")
		fmt.Fprintln(stderr, tryHelp)
		return exitFailure
	}

	s := newRunState(o, stdin, stdout, stderr)
	defer s.close()
	stop := installStopSignal()
	defer stop.release()
	s.stopped = stop.stopped
	// A question of FR-12 blocks on stdin, and a caught signal does not interrupt a
	// blocked read on its own: without this the run sat at the question through Ctrl-C
	// and moved the operand when an answer arrived afterwards. rm dies there.
	s.prompt.stop = stop.fire

	// FR-4: the identity of '/' that the failsafe compares operands against, taken once
	// per run before anything is asked or touched. Without it there is no failsafe to
	// warn about, and the run says so instead of going on to move what the failsafe
	// exists to protect.
	if err := s.enableRootFailsafe(); err != nil {
		return reportError(err, stderr)
	}

	// FR-14: `-I` asks once for the whole run before it touches anything, when the run
	// is the kind of run it is there to guard — a recursive one, or one with more than
	// three operands. Before the loop, because "no" has to leave every operand alone,
	// and after the check for missing operands, because rm answers `missing operand` to
	// `trash -I -r` rather than asking about an empty list (docs/stage2.md §1 п. 2).
	if o.promptOnce && (o.recursive || len(o.operands) > 3) {
		if code, proceed := s.onceQuestion(); !proceed {
			return code
		}
	}

	return s.runOperands(o.operands)
}

// onceQuestion asks the one-time question of FR-14 and says whether the run may go on.
// It returns the exit code the run ends with when the answer is not "yes", and the two
// ways of not getting a "yes" are different endings: an answer of "no" is a run that did
// not happen (FR-13, exit 0, nothing touched), a signal is a run that was stopped (FR-37,
// exit 130, nothing touched, no error line). answer() cannot tell them apart — it only
// says "not yes" — so this is where the difference is taken back apart, the same way
// runOperands does it after the loop for the per-operand questions. The question of FR-14
// stands before that loop, so the check has to be repeated here: without it a Ctrl-C at
// this one question exits 0 and says nothing, and a script reads it as success.
func (s *runState) onceQuestion() (int, bool) {
	proceed, err := s.prompt.askOnce(len(s.o.operands), s.o.recursive)
	if err != nil {
		// The question could not be printed. That is not an answer, so nothing moves
		// and the run says so rather than continuing as if it had asked.
		diagf(s.stderr, "%v", err)
		return exitFailure, false
	}
	if !proceed {
		if s.stopped != nil && s.stopped() {
			return exitSignal, false
		}
		return exitOK, false
	}
	return exitOK, true
}

// runOperands processes every operand and returns the exit code. An error on one
// operand does not cancel the others (FR-36); --fail-fast stops at the first one. The
// exit code is 1 if anything failed and 0 otherwise, and a signal stops the loop with
// 130 (FR-37) between operands rather than in the middle of the rename, which the
// kernel makes atomic (FR-30).
//
// The loop is separate from removeMode so that the stop condition can be set by a test
// without sending a signal to the whole test binary; the signal path itself is covered
// by TestStopSignalFollowsARealSignal.
func (s *runState) runOperands(args []string) int {
	failed := false
	for _, arg := range args {
		if s.stopped != nil && s.stopped() {
			return exitSignal
		}
		_, err := s.moveOperand(arg)
		if err == nil {
			continue
		}
		if errors.Is(err, errDeclined) {
			// FR-13: an answer of "no" leaves the operand where it is and is not a
			// failure. Printing it would turn every declined question into an error line,
			// and counting it would make `trash -i x` with the answer "n" exit 1 where rm
			// exits 0. It is decided before -f is consulted: the two rules answer
			// different questions about the same operand.
			continue
		}
		if hidden, ok := hiddenByForce(err, s.o); ok && hidden {
			continue // FR-8: -f makes "there was nothing there" a non-event
		}
		for _, line := range errorLines(err) {
			diagf(s.stderr, "%s", line)
		}
		failed = true
		if s.o.failFast {
			break // FR-36
		}
	}
	if s.stopped != nil && s.stopped() {
		return exitSignal
	}
	if failed {
		return exitFailure
	}
	return exitOK
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// stopSignal is the FR-37 wait: SIGINT and SIGTERM stop the operand loop between two
// operands, and the run ends with 130 like a shell-killed job, without pretending that
// anything was interrupted mid-rename (FR-30 makes that impossible).
//
// The signals are caught rather than allowed to kill the process so that the exit code
// is the promised one. signal.Notify does not disturb the rename in progress, and
// release puts the terminal back for the caller, which matters most in tests: a handler
// left installed would swallow Ctrl-C for the rest of the test binary's life.
type stopSignal struct {
	ch chan os.Signal
	// fire is closed on the first signal. It exists because a receive hands a value to
	// one receiver only: the operand loop asks stopped(), while a blocked question of
	// FR-12 has to wait for the same signal without eating the one the loop reads.
	fire chan struct{}
	done chan struct{}
}

// installStopSignal takes the handler for the duration of one run.
func installStopSignal() *stopSignal {
	st := &stopSignal{
		ch:   make(chan os.Signal, 1),
		fire: make(chan struct{}),
		done: make(chan struct{}),
	}
	signal.Notify(st.ch, syscall.SIGINT, syscall.SIGTERM)
	go st.watch()
	return st
}

// watch turns the first signal into a closed fire. A blocked read is not interrupted by
// a caught signal on its own, so anything waiting for input waits on fire instead: since
// the questions of FR-12 the program does block on stdin, and rm dies at a prompt on
// Ctrl-C instead of going on to move what it had asked about.
//
// The goroutine ends with the run: release closes done, and a signal that already
// arrived leaves it nothing to do.
func (st *stopSignal) watch() {
	select {
	case <-st.ch:
		close(st.fire)
	case <-st.done:
	}
}

// stopped reports whether a signal has arrived. It is sticky by construction: fire is
// closed once and stays closed. A signal that arrives while an operand is being moved
// therefore still stops the run after that operand.
func (st *stopSignal) stopped() bool {
	select {
	case <-st.fire:
		return true
	default:
		return false
	}
}

func (st *stopSignal) release() {
	signal.Stop(st.ch)
	select {
	case <-st.done:
	default:
		close(st.done)
	}
}

// run is the testable body of main.
func run(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o, err := parseArgs(argv)
	if err != nil {
		attachLeadingHyphenHint(err, argv)
		return reportError(err, stderr)
	}
	switch o.special {
	case specialHelp:
		printUsage(stdout)
		return exitOK
	case specialVersion:
		printVersion(stdout)
		return exitOK
	}
	if err := checkOptionConflicts(o); err != nil {
		return reportError(err, stderr)
	}
	// The mode is chosen only now: the line is legal, so exactly one mode option can
	// have been given, and the dispatch below has something true to read. Before stage 3
	// every mode option was refused while still unimplemented, so this assignment had
	// nothing to select and the line below would have been dead code — which is why it
	// arrives with the first mode that can be dispatched rather than earlier.
	o.resolveMode()
	fn, ok := modes[o.mode]
	if !ok {
		diagf(stderr, "%v (mode %s)", errNotImplemented, o.mode)
		return exitFailure
	}
	return fn(o, stdin, stdout, stderr)
}
