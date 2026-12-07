package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestParallelRunsWriteOneJournalIsAC18 — ten real processes, one basket.
//
// The rule under test is FR-43: every write to the index is serialized by flock, so
// concurrent runs lose neither records nor names. The unit tests of the journal write from
// one process and read back what they wrote; that cannot show a torn line or a stolen name,
// because there is nothing to race with. So this test spawns processes. They are the test
// binary re-running itself (the helper at the bottom), which keeps the test hermetic: no
// path to a built binary, no install step, and the same `run()` a user reaches.
//
// The children wait on a byte on stdin, so the parent releases them together. Without that
// the scheduler would spread them out and the test would exercise a queue rather than a
// race.
func TestParallelRunsWriteOneJournal(t *testing.T) {
	t.Run("ten operands, ten records", func(t *testing.T) {
		dir := t.TempDir()
		basket := testBasketOverride(t, dir, "trash-ac18")
		uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))

		var operands []string
		for i := 0; i < 10; i++ {
			p := filepath.Join(dir, "f"+strconv.Itoa(i))
			if err := os.WriteFile(p, []byte("payload "+strconv.Itoa(i)), 0o600); err != nil {
				t.Fatal(err)
			}
			operands = append(operands, p)
		}

		codes, outputs := runParallelChildren(t, operands)
		for i, code := range codes {
			if code != exitOK {
				t.Errorf("child %d exited %d, want %d:\n%s", i, code, exitOK, outputs[i])
			}
		}

		names := movedNames(t, uidDir)
		if len(names) != 10 {
			t.Errorf("the basket holds %d objects (%v), want 10", len(names), names)
		}
		records := readJournalRecords(t, uidDir)
		if len(records) != 10 {
			t.Errorf("the index has %d trashed records, want 10\n%s", len(records), journalText(t, uidDir))
		}
		seen := map[string]bool{}
		for _, r := range records {
			id := string(r.ID)
			if seen[id] {
				t.Errorf("id %q appears twice: two runs claimed the same name", id)
			}
			seen[id] = true
			if r.State != stateTrashed {
				t.Errorf("record for %q has state %q, want %q", r.ID, r.State, stateTrashed)
			}
			if _, err := lstatPath(filepath.Join(uidDir, id)); err != nil {
				t.Errorf("the index names %q, which is not in the basket: %v", id, err)
			}
		}
		// Every payload is still there. This is the half of AC-18 that is about data:
		// a lost record or a stolen name is invisible until somebody looks for the
		// content by source path rather than by name.
		payloads := map[string]bool{}
		for _, name := range names {
			data, err := os.ReadFile(filepath.Join(uidDir, name))
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			payloads[string(data)] = true
		}
		for i := 0; i < 10; i++ {
			if want := "payload " + strconv.Itoa(i); !payloads[want] {
				t.Errorf("%q is not in the basket: a concurrent run lost it", want)
			}
		}
	})

	// The same race on one name. This is the case the 1c4 report left open: with the
	// clock-free naming there is nothing to collide, so the EEXIST branch of the loop was
	// never taken and the mutant that ignores it stayed green.
	t.Run("ten operands of the same name", func(t *testing.T) {
		dir := t.TempDir()
		basket := testBasketOverride(t, dir, "trash-ac18same")
		uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))

		// Same base name, ten different sources: the name in the basket is what
		// collides. The sources are directories because the operand's own directory is
		// where the name comes from.
		var operands []string
		for i := 0; i < 10; i++ {
			sub := filepath.Join(dir, "src"+strconv.Itoa(i))
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(sub, "same")
			if err := os.WriteFile(p, []byte("copy "+strconv.Itoa(i)), 0o600); err != nil {
				t.Fatal(err)
			}
			operands = append(operands, p)
		}

		codes, outputs := runParallelChildren(t, operands)
		for i, code := range codes {
			if code != exitOK {
				t.Errorf("child %d exited %d, want %d:\n%s", i, code, exitOK, outputs[i])
			}
		}

		names := movedNames(t, uidDir)
		if len(names) != 10 {
			t.Errorf("the basket holds %d objects, want 10: %v", len(names), names)
		}
		records := readJournalRecords(t, uidDir)
		if len(records) != 10 {
			t.Errorf("the index has %d trashed records, want 10:\n%s", len(records), journalText(t, uidDir))
		}
		var contents []string
		for _, name := range names {
			data, err := os.ReadFile(filepath.Join(uidDir, name))
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			contents = append(contents, string(data))
		}
		if len(contents) != 10 {
			t.Fatalf("only %d of the 10 objects are readable", len(contents))
		}
		// No copy was overwritten: ten distinct payloads, whatever names they got.
		seen := map[string]bool{}
		for _, c := range contents {
			if seen[c] {
				t.Errorf("two objects hold %q: a collision overwrote one of them", c)
			}
			seen[c] = true
		}
		for i := 0; i < 10; i++ {
			if !seen["copy "+strconv.Itoa(i)] {
				t.Errorf("copy %d is gone", i)
			}
		}
	})
}

// TestCollisionRetryTakesTheNextSuffix walks through the door the parallel test opens:
// the probe found a name free, and by the time the rename ran somebody else held it. That
// is the only way FR-32's retry branch is ever reached — `lstat` on a name that is there
// always says "there" — so a test that does not create the race leaves the branch, and a
// mutant inside it, untouched.
//
// The race is created by a second process claiming the name the child is about to rename
// to. The child stages its record before the rename (FR-42), and the staged record names
// that very name, so the witness needs no knowledge of the naming scheme: it waits for a
// staged record, creates the file it names, and the child's rename answers EEXIST.
//
// Nothing synchronizes the witness with the child's rename, so this is a race rather than
// a schedule: the loop over rounds is what makes it a test instead of a coin toss. Every
// round must keep its data; a round in which nobody was refused proves nothing, and if no
// round ever refuses anybody the test says so instead of passing silently.
func TestCollisionRetryTakesTheNextSuffix(t *testing.T) {
	const rounds = 15

	dir, wantWindow := slowSyncDir(t)
	t.Logf("the witness needs %s between the staged record and the rename; this root flushes in %s",
		"the time the journal takes to reach the disk", wantWindow)

	everRefused := false
	for round := 0; round < rounds; round++ {
		// A distinct basket per round: the name is pid-based, so every round of one
		// process would otherwise be told the basket of the previous round already
		// exists, and the fixture removes it only when the test ends.
		basket := testBasketOverride(t, dir, fmt.Sprintf("trash-ac18door%d", round))
		uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))
		victim := filepath.Join(dir, "claimed")
		if err := os.WriteFile(victim, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}

		// The child moves one operand; the witness watches the journal and claims the
		// name the staged record announces.
		stop := make(chan struct{})
		claimed := make(chan string, 1)
		go watchStagedAndClaim(t, uidDir, stop, claimed)

		codes, outputs := runParallelChildren(t, []string{victim})
		close(stop)
		claimedName := <-claimed

		if codes[0] != exitOK {
			t.Fatalf("round %d: the child exited %d, want %d:\n%s",
				round, codes[0], exitOK, outputs[0])
		}
		if claimedName == "" {
			continue // the witness was too slow this time; the round proved nothing
		}
		everRefused = true

		// The refused name stays in the index as `staged` and never as `trashed`: the
		// object is not there, and FR-43 says --fsck resolves it. The moved object is
		// the next suffix.
		if got := stateOfRecord(t, uidDir, claimedName); got != "staged" {
			t.Errorf("round %d: the refused name %q has state %q in the index, want staged",
				round, claimedName, got)
		}
		names := movedNames(t, uidDir)
		// The basket holds two entries now: the placeholder the witness claimed, and the
		// object the run actually moved.
		var moved []string
		for _, n := range names {
			if n != claimedName {
				moved = append(moved, n)
			}
		}
		if len(moved) != 1 {
			t.Fatalf("round %d: besides the claimed %q the basket holds %v, want one moved object",
				round, claimedName, names)
		}
		if !strings.HasPrefix(moved[0], claimedName+"-") {
			t.Errorf("round %d: the object landed on %q, want the next suffix of %q",
				round, moved[0], claimedName)
		}
		data, err := os.ReadFile(filepath.Join(uidDir, moved[0]))
		if err != nil || string(data) != "mine" {
			t.Fatalf("round %d: the moved object holds %q, %v, want %q", round, data, err, "mine")
		}
		t.Logf("round %d: %q was claimed, the run moved it as %q", round, claimedName, moved[0])
		return // one observed refusal is the whole point
	}
	if !everRefused {
		t.Fatalf("in %d rounds nothing was ever refused: the retry branch is not being "+
			"exercised, so this test no longer proves the collision is retried", rounds)
	}
}

// slowSyncDir returns a directory on a filesystem whose journal writes the witness can get
// inside of, and says how wide that gap is.
//
// The collision test needs to slip a file between the staged record and the rename. Those
// two are separated by the fsync of the journal, which on a real disk is milliseconds and
// on tmpfs is about a microsecond — on tmpfs the witness simply cannot arrive in time and
// the test would report that the retry never happened, which is a statement about the
// machine's clock rather than about the code. So the test measures the candidates and says
// so instead of pretending to have proved something.
func slowSyncDir(t *testing.T) (string, time.Duration) {
	t.Helper()
	for _, root := range diskRootCandidates() {
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			t.Logf("collision window: %s is not a directory (%v): skipped", root, err)
			continue
		}
		dir, err := os.MkdirTemp(root, "trash-ac18door")
		if err != nil {
			t.Logf("collision window: cannot create a scratch directory under %s: %v", root, err)
			continue
		}
		median, err := journalFlushWidth(dir)
		if err != nil {
			os.RemoveAll(dir)
			t.Fatalf("probe under %s: %v", root, err)
		}
		if median < 200*time.Microsecond {
			os.RemoveAll(dir)
			t.Logf("collision window: %s flushes a journal write in %s, too fast to slip the witness in", root, median)
			continue
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		return dir, median
	}
	t.Skipf("no disk-backed filesystem root among %v: the collision window is the journal flush, which needs a disk", diskRootCandidates())
	return "", 0
}

// journalFlushWidth measures how long an fsync of one writable file takes in dir.
func journalFlushWidth(dir string) (time.Duration, error) {
	probe := filepath.Join(dir, "fsync-probe")
	fd, err := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	defer fd.Close()
	defer os.Remove(probe)

	var samples []time.Duration
	for i := 0; i < 5; i++ {
		if _, err := fd.Write([]byte("probe")); err != nil {
			return 0, err
		}
		start := time.Now()
		if err := fd.Sync(); err != nil {
			return 0, err
		}
		samples = append(samples, time.Since(start))
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	return samples[len(samples)/2], nil
}

// ac18ChildEnv marks a process as an AC-18 child and carries the operand it must move.
const (
	ac18ChildEnv = "TRASH_TEST_AC18_CHILD_OPERAND"
)

// runParallelChildren starts one child per operand, releases them together and waits.
func runParallelChildren(t *testing.T, operands []string) ([]int, []string) {
	t.Helper()
	type result struct {
		code   int
		output string
	}
	results := make([]result, len(operands))
	cmds := make([]*exec.Cmd, len(operands))
	pipes := make([]io.WriteCloser, len(operands))
	outs := make([]*strings.Builder, len(operands))

	for i, op := range operands {
		cmd := exec.Command(os.Args[0], "-test.run", "^TestAC18ChildMovesOneOperand$")
		cmd.Env = append(os.Environ(), ac18ChildEnv+"="+op)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatalf("stdin for child %d: %v", i, err)
		}
		out := new(strings.Builder)
		cmd.Stdout = out
		cmd.Stderr = out
		cmds[i], pipes[i], outs[i] = cmd, stdin, out
		if err := cmd.Start(); err != nil {
			t.Fatalf("start child %d: %v", i, err)
		}
	}

	// Released together: a child blocks until its stdin gets a line.
	for _, p := range pipes {
		if _, err := p.Write([]byte("go\n")); err != nil {
			t.Errorf("release: %v", err)
		}
		p.Close()
	}
	for i, cmd := range cmds {
		err := cmd.Wait()
		code := exitOK
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Errorf("wait child %d: %v", i, err)
				continue
			}
			code = ee.ExitCode()
		}
		results[i] = result{code: code, output: outs[i].String()}
	}
	codes := make([]int, len(results))
	outputs := make([]string, len(results))
	for i, r := range results {
		codes[i], outputs[i] = r.code, r.output
	}
	return codes, outputs
}

// TestAC18ChildMovesOneOperand is not a test. It is the entry point of a child process:
// the parent re-runs this binary with AC18ChildEnv set and this test selected, the child
// waits for the release byte and then moves one operand through run(), the same function
// main calls. When the suite runs normally the variable is unset and this skips.
func TestAC18ChildMovesOneOperand(t *testing.T) {
	operand := os.Getenv(ac18ChildEnv)
	if operand == "" {
		t.Skip("not a child process: " + ac18ChildEnv + " is unset")
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr, "child: no release:", err)
		os.Exit(exitFailure)
	}
	_ = line
	code := run([]string{"-v", operand}, strings.NewReader(""), os.Stdout, os.Stderr)
	os.Exit(code)
}

// watchStagedAndClaim reads the index until a record appears in state `staged`, then
// creates that name in the basket so the rename that follows it finds the name taken.
// Creating with O_EXCL is what makes this a refusal rather than an overwrite: if the child
// won the race, the witness's create fails and the round proves nothing.
func watchStagedAndClaim(t *testing.T, uidDir string, stop <-chan struct{}, claimed chan<- string) {
	journal := filepath.Join(uidDir, indexName)
	for {
		select {
		case <-stop:
			claimed <- ""
			return
		default:
		}
		data, err := os.ReadFile(journal)
		if err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if line == "" {
					continue
				}
				var rec struct {
					ID    string `json:"id"`
					State string `json:"state"`
				}
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					continue // a line the child is still writing
				}
				if rec.State != "staged" || rec.ID == "" {
					continue
				}
				f, err := os.OpenFile(filepath.Join(uidDir, rec.ID),
					os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					continue // too late: the child already renamed onto that name
				}
				f.Close()
				claimed <- rec.ID
				return
			}
		}
	}
}

// readJournalRecords returns the records the index ends in: one per id, after the state
// machine has folded staged/committed pairs. It reuses the program's own reader, because a
// test that re-implemented the journal would be testing its own implementation.
func readJournalRecords(t *testing.T, uidDir string) []indexRecord {
	t.Helper()
	fd, err := openatDir(atFDCWD, uidDir, false)
	if err != nil {
		t.Fatalf("open %s: %v", uidDir, err)
	}
	defer closeFD(fd)
	recs, err := readIndex(fd, os.Stderr)
	if err != nil {
		t.Fatalf("readIndex %s: %v", uidDir, err)
	}
	var out []indexRecord
	for _, r := range recs {
		if r.State == stateTrashed {
			out = append(out, r)
		}
	}
	return out
}

func stateOfRecord(t *testing.T, uidDir, id string) string {
	t.Helper()
	fd, err := openatDir(atFDCWD, uidDir, false)
	if err != nil {
		t.Fatalf("open %s: %v", uidDir, err)
	}
	defer closeFD(fd)
	recs, err := readIndex(fd, os.Stderr)
	if err != nil {
		t.Fatalf("readIndex %s: %v", uidDir, err)
	}
	if r, ok := recs[id]; ok {
		return r.State
	}
	return ""
}

func journalText(t *testing.T, uidDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(uidDir, indexName))
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return string(data)
}
