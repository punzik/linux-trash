package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// AC15FilesEnv asks for the AC-15 measurement with a tree of this many files. It
// is unset in an ordinary `go test ./src/`, where the test skips: a million files
// costs tens of seconds to create and tens more to remove, and the promise is
// about a run the suite already proves correct on small trees. The gate step sets
// it to the number AC-15 names and treats a skip as a failure, for the same reason
// the retry step does — a check that did not happen cannot be green.
const ac15FilesEnv = "TRASH_AC15_FILES"

// ac15Operands is how many operands every measured run carries, and the number of
// renameat2 calls each of them must issue.
const ac15Operands = 3

// TestAC15WholeTreeMoveHasConstantCost is AC-15: `trash -r` of a tree of a million
// files finishes in under two seconds, issues exactly one renameat2 per operand,
// and never reads the tree it is moving.
//
// NFR-2 states the same promise as a complexity claim, and these are that claim
// from three sides. The wall time says the user does not wait for the contents. The
// renameat2 count says the engine performed one operation per operand, not one per
// object. The absence of `getdents` says nothing walked the tree — the part no
// timing can prove, because a fast walk is still a walk, and X-14, X-15 and X-16
// all rest on the fact that this program does not look inside the operand it moves.
//
// The counts come from `strace -c`, which is the evidence AC-15 names, and the same
// command runs over two fixtures of the same shape: an operand holding a million
// files and an operand holding one. Equal counts are O(1) in the only sense that
// matters here — the cost of an operand does not depend on what is inside it.
func TestAC15WholeTreeMoveHasConstantCost(t *testing.T) {
	want := os.Getenv(ac15FilesEnv)
	if want == "" {
		t.Skipf("%s is not set: AC-15 needs an explicit file count, and the gate step gives it "+
			"the number AC-15 names (1000000)", ac15FilesEnv)
	}
	fileCount, err := strconv.Atoi(want)
	if err != nil || fileCount < 1 {
		t.Fatalf("%s=%q is not a positive number of files", ac15FilesEnv, want)
	}
	if _, err := exec.LookPath("strace"); err != nil {
		t.Skipf("strace is not available, and AC-15 is the syscall counts: %v", err)
	}

	bin := buildParityBinary(t)
	scratch, table := ac15Scratch(t)

	wide := ac15Fixture{name: "wide", files: fileCount, subs: 1000}
	// The control has the same number of operands and the same shape, with one file
	// under the first operand instead of a million.
	narrow := ac15Fixture{name: "narrow", files: 1, subs: 1}
	warm := ac15Fixture{name: "warm", files: 1, subs: 1}
	ac15Build(t, scratch, wide, narrow, warm)
	sibs := ac15Siblings(t, scratch)

	// NFR-2 states the O(1) promise *above* the cost of creating and checking
	// `.trash`, and that qualification has to be in the measurement or the first run
	// charges the two `mkdirat` calls of the basket to whichever operand happened to
	// go first. The warm-up makes that cost history: it moves a fixture of its own,
	// which stays in the basket and is counted below. Only `warm` is passed — the
	// siblings are operands of the *measured* runs, and moving them here would leave
	// the next run with nothing to move and a `cannot move 'sib0'` where a measurement
	// should be.
	ac15Run(t, bin, scratch, table, ac15Argv(warm, nil))

	// Counted first, on the fixture AC-15 names: the million-file tree has to be the
	// thing measured, not a smaller stand-in for it.
	wideArgv := ac15Argv(wide, sibs)
	counts := ac15Syscalls(t, bin, scratch, table, wideArgv)
	// The walk check reads the *untraced-everything* table, where a missing row can
	// only mean no calls: nothing was filtered out, so "getdents is not in the table"
	// and "getdents was not called" are the same statement here.
	if counts["getdents"] != 0 || counts["getdents64"] != 0 {
		t.Errorf("the run read the tree it was moving: getdents=%d getdents64=%d (NFR-2 forbids the walk)",
			counts["getdents"], counts["getdents64"])
	}
	if counts["renameat2"] != ac15Operands {
		t.Errorf("renameat2 calls = %d, want exactly one per operand (%d) (FR-35)",
			counts["renameat2"], ac15Operands)
	}

	// The operand has to be *gone* from where it stood. The basket count alone would
	// also be satisfied by a program that copied the tree and left the original in
	// place, which is not a move and not what the user keeps.
	if _, err := os.Lstat(filepath.Join(scratch, wide.name)); !os.IsNotExist(err) {
		t.Errorf("%s is still where it was after a successful move (err=%v)", wide.name, err)
	}

	// A whole-tree rename that silently dropped a subtree would still print one line
	// and exit 0, so the basket is counted before anything is put back.
	all := append([]ac15Fixture{wide, narrow, warm}, sibs...)
	// The warm-up fixture is still in here, and its file is part of the total.
	ac15CheckBasket(t, scratch, wide.files+len(sibs)+warm.files)
	ac15RestoreAll(t, scratch, all...)

	// The same command again, this time without a tracer attached: the two seconds
	// are the program's budget, and strace pays for the privilege of counting.
	start := time.Now()
	ac15Run(t, bin, scratch, table, wideArgv)
	elapsed := time.Since(start)
	if elapsed >= 2*time.Second {
		t.Errorf("moving a tree of %d files took %s; AC-15 gives 2 s", fileCount, elapsed)
	}
	// Put back what this run moved, before the next one: the run took the tree *and*
	// its siblings, and a measurement of the control operand that started with the
	// siblings missing is not a control. The first version restored only the fixtures
	// and left the two `sib` directories in the basket, so the next run died with
	// `cannot move 'sib0'`.
	ac15RestoreAll(t, scratch, all...)

	// The O(1) comparison cannot use the totals above. A Go program's untraced
	// syscalls include the runtime's own — futex, nanosleep, clone, mmap — and those
	// follow the scheduler and the collector, not the tree: the first version of this
	// check compared totals and failed on a five-thousand-file tree with a difference
	// of seven calls that had nothing to do with the operand. What has to be constant
	// is the work the run does *on paths*, and that is what the filtered run counts:
	// the classes `%file` and `%dir` hold every call a walk would use, and none of the
	// scheduler's.
	path := ac15PathSyscalls(t, bin, scratch, table, wideArgv)
	// Every run below takes the tree *and* its siblings, so every run has to give
	// them back before the next one starts. Missing one of these left the next run
	// with `cannot move 'sib0'`: the run that failed was the control measurement,
	// which is the one run whose absence would have made the comparison meaningless.
	ac15RestoreAll(t, scratch, all...)
	thinPath := ac15PathSyscalls(t, bin, scratch, table, ac15Argv(narrow, sibs))
	if path["total"] <= 0 || thinPath["total"] <= 0 {
		t.Fatalf("the path filter saw %d and %d calls: a filter that matches nothing makes every "+
			"comparison below equal, so it proves nothing and must not be trusted",
			path["total"], thinPath["total"])
	}
	if path["renameat2"] != ac15Operands || thinPath["renameat2"] != ac15Operands {
		t.Errorf("renameat2 under the path filter: %d and %d, want %d (the filter cannot see the "+
			"operation AC-15 counts, so the comparison is not the one it claims to be)",
			path["renameat2"], thinPath["renameat2"], ac15Operands)
	}
	if path["total"] != thinPath["total"] {
		t.Errorf("the %d-file operand cost %d path syscalls and the one-file operand %d: the work an "+
			"operand costs depends on what is inside it (NFR-2 says O(1) over the contents)",
			fileCount, path["total"], thinPath["total"])
	}
	for _, name := range []string{"renameat2", "getdents", "getdents64"} {
		if path[name] != thinPath[name] {
			t.Errorf("%s: %d calls for the %d-file operand, %d for the one-file one",
				name, path[name], fileCount, thinPath[name])
		}
	}

	// The summary line reports what the walk check found rather than what it hoped to
	// find: a red run that still prints “no getdents” underlines the errors above it with a
	// contradiction, and the log is what the gate step and a human both read.
	walked := path["getdents"] + path["getdents64"]
	walkText := "no getdents"
	if walked != 0 {
		walkText = fmt.Sprintf("getdents=%d getdents64=%d", path["getdents"], path["getdents64"])
	}

	t.Logf("AC-15: %d files moved in %s; %d syscalls in all, %d of them on paths, %d renameat2 for "+
		"%d operands, %s; the one-file operand cost the same %d path syscalls",
		fileCount, elapsed, counts["total"], path["total"], counts["renameat2"], ac15Operands,
		walkText, thinPath["total"])
}

// ac15Fixture is one operand of the measured run: a directory tree of this many
// files spread over this many subdirectories. The depth is fixture, not scenery: an
// engine that walked the tree would have to descend a million entries, and a
// program that only renames never learns the difference between one subdirectory
// and a thousand.
type ac15Fixture struct {
	name  string
	files int
	subs  int
}

// ac15Build creates the fixtures under the scratch.
func ac15Build(t *testing.T, scratch string, fixtures ...ac15Fixture) {
	t.Helper()
	for _, f := range fixtures {
		root := filepath.Join(scratch, f.name)
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatal(err)
		}
		subs := make([]string, 0, f.subs)
		for i := 0; i < f.subs; i++ {
			d := filepath.Join(root, fmt.Sprintf("sub%04d", i))
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
			subs = append(subs, d)
		}
		per := f.files / f.subs
		extra := f.files - per*f.subs
		t0 := time.Now()
		for i, d := range subs {
			n := per
			if i < extra {
				n++
			}
			for j := 0; j < n; j++ {
				file, err := os.OpenFile(filepath.Join(d, fmt.Sprintf("f%07d", j)),
					os.O_CREATE|os.O_WRONLY, 0o644)
				if err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Logf("fixture %s: %d files in %d directories, built in %s", f.name, f.files, f.subs, time.Since(t0))
	}
}

// ac15Siblings creates the operands that accompany the tree in every measured run.
// They are the same objects in both runs, so the only difference between the two
// argvs is the operand under test.
func ac15Siblings(t *testing.T, scratch string) []ac15Fixture {
	t.Helper()
	out := make([]ac15Fixture, 0, ac15Operands-1)
	for i := 0; i < ac15Operands-1; i++ {
		out = append(out, ac15Fixture{name: fmt.Sprintf("sib%d", i), files: 1, subs: 1})
	}
	ac15Build(t, scratch, out...)
	return out
}

// ac15Argv is the argv of a measured run: the operand under test first, then the
// siblings. The warm-up passes no siblings and gets a run of one operand.
func ac15Argv(main ac15Fixture, sibs []ac15Fixture) []string {
	argv := make([]string, 0, ac15Operands)
	argv = append(argv, main.name)
	for _, s := range sibs {
		argv = append(argv, s.name)
	}
	return argv
}

// ac15Scratch returns a directory the program is told is the root of its own
// filesystem, and the mount table that says so. It is the declaration the AC-3
// harness makes (parityMountTable), here for the same reason: the basket belongs to
// the filesystem root, and a million files deposited in the machine's real
// `/.trash` is not a test that cleans up after itself. Declared this way the basket
// is one directory inside t.TempDir.
func ac15Scratch(t *testing.T) (scratch, table string) {
	t.Helper()
	base := t.TempDir()
	scratch = filepath.Join(base, "fs")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	root := canonicalPath(t, scratch)
	var st syscall.Stat_t
	if err := syscall.Stat(root, &st); err != nil {
		t.Fatalf("stat scratch: %v", err)
	}
	table = filepath.Join(base, "mountinfo")
	if err := os.WriteFile(table, []byte(parityMountTable(t, root, st.Dev)), 0o600); err != nil {
		t.Fatal(err)
	}
	// What the measurement is taken on belongs in the log next to the numbers: a
	// wall time without the filesystem under it is a number nobody can reuse, and
	// `TMPDIR` is what decides it (the gate step points it at the scratch volume,
	// which is a real disk, and `docs/docker-gate.md` §3 keeps the two columns apart).
	if entries, err := readMountTable("/proc/self/mountinfo"); err == nil {
		if real, err := fsRootFor(root, entries); err == nil {
			t.Logf("AC-15 fixture %s is on %s (%s)", root, real.fsType, real.source)
		}
	}
	// The harness sets the table for the child processes it starts (ac15Run), and
	// also for this process, because the basket helpers below read the same layout
	// the program wrote and must resolve it the way the program does. `t.Setenv`
	// rather than `os.Setenv` because a developer's own TRASH_MOUNTINFO belongs to the
	// developer and has to come back when this test ends, not stay unset for the rest of
	// the test binary's life.
	t.Setenv("TRASH_MOUNTINFO", table)
	return scratch, table
}

// ac15Run runs the program over the operands with the fixture's mount table and
// nothing else inherited: an inherited TRASH_MOUNTINFO or TRASH_DIRNAME would
// measure a build that was not the one under test. The operands are relative names
// run from the scratch, which is what a user types, so the run's working directory
// is the scratch and not the directory the table happens to sit in.
func ac15Run(t *testing.T, bin, scratch, table string, operands []string) {
	t.Helper()
	args := append([]string{"-r"}, operands...)
	cmd := exec.Command(bin, args...)
	cmd.Dir = scratch
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"), "TRASH_MOUNTINFO=" + table}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", bin, args, err, out)
	}
}
