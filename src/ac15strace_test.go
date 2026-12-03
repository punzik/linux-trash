package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// This file is the measuring instrument of AC-15: it runs the program under
// `strace -c`, reads the table the tracer printed, and hands the counts to
// TestAC15WholeTreeMoveHasConstantCost in ac15_test.go. It is a separate file for the
// same reason the syscall-discipline rules are: the reader of a tracer's output is a
// thing that can be wrong on its own, and it has its own test here.

// ac15PathCalls is the set of syscalls the O(1) comparison is taken over: every call
// that names a path, plus `getdents64`, which is how a walk would be seen.
//
// They are named one by one rather than picked by class on purpose. The classes are
// strace's own idea and are not stable across versions — this strace (6.13) has no
// `%dir` at all, and its `%file` does *not* contain `getdents64`, which lives in
// `%desc` along with every read and write of the run. A filter that quietly excludes
// the one syscall the promise is about would leave the comparison comparing nothing,
// and equal counts of nothing are easy to read as a pass.
const ac15PathCalls = "openat,openat2,creat,link,linkat,unlink,unlinkat,symlink,symlinkat," +
	"rename,renameat,renameat2,mkdir,mkdirat,rmdir,truncate,ftruncate,chmod,fchmod," +
	"fchmodat,chown,fchown,lchown,fchownat,utime,utimensat,stat,statx,newfstatat,lstat," +
	"readlink,readlinkat,access,faccessat,faccessat2,mknod,mknodat,getdents,getdents64," +
	"statfs,fstatfs"

// (The list is checked by TestAC15PathCallListIsOneTheTracerKnows: a name the
// installed strace does not know makes the whole `-e trace=` option invalid, which
// is a hard error rather than a silent narrowing, but it fails inside the measured
// run, and a reviewer should not have to guess whether the list drifted.)

// ac15Syscalls runs the program under `strace -c` and returns the counts it
// printed, with the grand total under "total". The summary is read whole rather
// than through a filter: `-e trace=renameat2` would hide the syscall this test
// looks for by not mentioning it, and "not in the output" must not be allowed to
// mean "zero calls".
func ac15Syscalls(t *testing.T, bin, scratch, table string, operands []string) map[string]int {
	t.Helper()
	return ac15Trace(t, nil, bin, scratch, table, operands)
}

// ac15PathSyscalls is the same measurement with the trace narrowed to the classes a
// walk would live in, which is the only version of the comparison that is not
// dominated by the runtime's own calls. The narrowing is also why the caller has to
// prove the filter saw something.
func ac15PathSyscalls(t *testing.T, bin, scratch, table string, operands []string) map[string]int {
	t.Helper()
	return ac15Trace(t, []string{"-e", "trace=" + ac15PathCalls}, bin, scratch, table, operands)
}

// ac15Trace runs the program under `strace -c` and returns the summary it printed.
// The whole summary is read rather than a filtered one for the unfiltered case:
// `-e trace=renameat2` would hide the syscall this test looks for by not mentioning
// it, and "not in the output" must not be allowed to mean "zero calls".
func ac15Trace(t *testing.T, straceFilter []string, bin, scratch, table string, operands []string) map[string]int {
	t.Helper()
	sum := filepath.Join(t.TempDir(), "strace-summary.txt")
	args := append([]string{"-f", "-c", "-o", sum}, straceFilter...)
	args = append(args, bin, "-r")
	args = append(args, operands...)
	cmd := exec.Command("strace", args...)
	cmd.Dir = scratch
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"), "TRASH_MOUNTINFO=" + table}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strace %v: %v: %s", operands, err, out)
	}
	data, err := os.ReadFile(sum)
	if err != nil {
		t.Fatalf("read the strace summary: %v", err)
	}
	counts, err := parseStraceSummary(string(data))
	if err != nil {
		t.Fatalf("strace summary of %v: %v", operands, err)
	}
	return counts
}

// parseStraceSummary reads the table `strace -c` printed: the call count of every
// syscall, plus the grand total under "total".
//
// The errors column is what makes this non-trivial: `strace` prints it only on the
// rows where a call actually failed, so one table mixes rows of different field
// counts, and a reader that counts from the end of the line reads the error count
// as the call count on exactly the rows that have one. The first version of this
// reader did that and read the total line — which carries an error count — as eight
// calls, which reported a million-file move as nine syscalls and passed.
//
// The four columns before `calls` (`% time`, `seconds`, `usecs/call`, `calls`) are
// always present, so the count is the fourth field, and a row is only trusted when
// it has the shape that says so: five fields with a non-numeric name at the end, or
// six with a numeric errors field before it. Anything else is an error rather than a
// row to skip — a skipped row is how a measurement that did not happen starts
// looking like a zero, and "no getdents in the map" is precisely the answer AC-15 is
// looking for.
func parseStraceSummary(data string) (map[string]int, error) {
	counts := map[string]int{}
	sawHeader := false
	for _, line := range strings.Split(data, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "% time") {
			sawHeader = true
			continue
		}
		row := strings.TrimSpace(line)
		if row == "" || strings.HasPrefix(row, "---") {
			continue
		}
		// With `-f` the summary file also carries the tracer's own words about the
		// threads it attached to and detached from (`12345 +++ killed by SIGKILL +++`,
		// `12345 ???( <detached ...>`), which are not rows of the table. They are
		// recognised by the thread number they start with rather than by a pattern
		// matched against their text, so that a row can never be mistaken for one:
		// the table's first field is a percentage or a number with a decimal point,
		// and a pid is an integer.
		if first, _, _ := strings.Cut(row, " "); looksLikePid(first) {
			continue
		}
		if !sawHeader {
			return nil, fmt.Errorf("a row before the `%% time` header, so this is not a `strace -c` table: %q", line)
		}
		fields := strings.Fields(line)
		name := fields[len(fields)-1]
		if name == "syscall" {
			continue // the header, when a table is read after a previous one
		}
		var cell string
		switch len(fields) {
		case 5:
			cell = fields[3]
		case 6:
			cell = fields[3]
			if _, err := strconv.Atoi(fields[4]); err != nil {
				return nil, fmt.Errorf("row %q has six fields and a non-numeric errors column", line)
			}
		default:
			return nil, fmt.Errorf("row %q has %d fields, want 5 or 6", line, len(fields))
		}
		n, err := strconv.Atoi(cell)
		if err != nil {
			return nil, fmt.Errorf("row %q has %q where the call count belongs: %v", line, cell, err)
		}
		if _, seen := counts[name]; seen {
			return nil, fmt.Errorf("syscall %q is listed twice, so this is more than one table and the "+
				"counts would be summed across runs: %s", name, line)
		}
		counts[name] = n
	}
	if !sawHeader {
		return nil, fmt.Errorf("no `%% time` header: this is not a `strace -c` summary\n%s", data)
	}
	if _, ok := counts["total"]; !ok {
		return nil, fmt.Errorf("the summary has no total line, so nothing was measured:\n%s", data)
	}
	return counts, nil
}

// looksLikePid reports whether the first field of a line is a bare integer, which is
// how strace labels the threads it attached to. A percentage ("57.60") and a plain
// call count are not integers in this table, and neither is a syscall name, so this
// cannot swallow a row.
func looksLikePid(field string) bool {
	if field == "" {
		return false
	}
	for i := 0; i < len(field); i++ {
		if field[i] < '0' || field[i] > '9' {
			return false
		}
	}
	return true
}

// ac15RestoreAll renames the fixtures back out of the basket, by the names the
// basket gave them (`<timestamp>-<name>`). The second measurement has to run over
// the same object: rebuilding a million files to move them twice would buy the same
// numbers a minute later.
func ac15RestoreAll(t *testing.T, scratch string, fixtures ...ac15Fixture) {
	t.Helper()
	uidDir := filepath.Join(scratch, trashDirName, strconv.Itoa(os.Getuid()))
	for _, f := range fixtures {
		matches, err := filepath.Glob(filepath.Join(uidDir, "*-"+f.name))
		if err != nil {
			t.Fatalf("look for %s in the basket: %v", f.name, err)
		}
		if len(matches) == 0 {
			continue // already where it belongs: the run before this one restored it
		}
		if len(matches) > 1 {
			t.Fatalf("%d basket entries for %s, the fixture was moved more than once", len(matches), f.name)
		}
		if err := os.Rename(matches[0], filepath.Join(scratch, f.name)); err != nil {
			t.Fatalf("restore %s: %v", matches[0], err)
		}
	}
}

// ac15CheckBasket counts what reached the basket. The expected number is the files
// of the operand under test plus one per sibling: what the run was given.
func ac15CheckBasket(t *testing.T, scratch string, wantFiles int) {
	t.Helper()
	uidDir := filepath.Join(scratch, trashDirName, strconv.Itoa(os.Getuid()))
	var files, dirs int
	err := filepath.Walk(uidDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || path == uidDir {
			return err
		}
		// The index is the record of the moves, not one of the moved objects; it
		// lives in the same directory and would otherwise be counted as a file the
		// run produced.
		if info.Name() == indexName {
			return nil
		}
		if info.IsDir() {
			dirs++
		} else {
			files++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the basket: %v", err)
	}
	if files != wantFiles {
		t.Errorf("the basket holds %d files, the run was given %d", files, wantFiles)
	}
	t.Logf("basket: %d files under %d directories", files, dirs)
}

// TestAC15StraceSummaryParserFeedsItself proves the reader of the AC-15 evidence can
// read the table it is given. Two shapes of a real `strace -c -f` output broke the
// first version, and both are fed to it here.
//
// The errors column is printed only on the rows where a call actually failed, so one
// table mixes rows of different field counts; a reader that counts from the end of
// the line reads the error count as the call count, and read the *total* line as
// eight calls — which reported a million-file move as nine syscalls and passed.
//
// The other shape is the tracer's own lines about the threads it attached to, which
// are not rows at all. Skipping them by pid is what makes a broken table parse
// cleanly, so the negative cases below are what keeps that skip honest.
func TestAC15StraceSummaryParserFeedsItself(t *testing.T) {
	const header = "% time     seconds  usecs/call     calls    errors syscall\n" +
		"------ ----------- ----------- --------- --------- ------------------\n"
	table := header +
		" 57.60    0.007770         138        56         4 futex\n" +
		" 17.27    0.002330          18       127           nanosleep\n" +
		"  0.04    0.000005         120       100         1 mkdirat\n" +
		"------ ----------- ----------- --------- --------- ------------------\n" +
		"100.00    0.013490         999       284         5 total\n"
	// A thread line and a second table row after it: both kinds of line are in the
	// file a `-f` run leaves, and the row still has to be read.
	withThreads := table +
		"2523684 +++ exited with 0 +++\n2523685 ???( <detached ...>\n" +
		"  0.00    0.000010           5         2           read\n"
	counts, err := parseStraceSummary(withThreads)
	if err != nil {
		t.Fatalf("a summary with thread lines is what `strace -f -c` prints: %v", err)
	}
	for name, want := range map[string]int{
		"futex": 56, "nanosleep": 127, "mkdirat": 100, "read": 2, "total": 284,
	} {
		if counts[name] != want {
			t.Errorf("%s: read %d calls, want %d", name, counts[name], want)
		}
	}

	// A table that cannot be read must be an error. Each case below is a table that
	// would answer "no getdents" for the wrong reason: an empty or partial map is
	// indistinguishable from a run that made no calls, and "no getdents" is exactly
	// the answer AC-15 wants to hear.
	for name, broken := range map[string]string{
		"no header":       "foo bar baz\n",
		"no total line":   header + "  1.00    0.000001           2         3           read\n",
		"row too short":   header + "ab\n100.00    0.013490         999       284         5 total\n",
		"count missing":   header + "100.00    0.013490         999       total\n",
		"count is text":   header + "100.00    0.013490         999     xxx         5 total\n",
		"six non-numeric": header + "100.00    0.013490         999       284       xxx       total\n",
		"row before it":   "  0.00    0.000001           2         3           read\n" + header,
		"same row twice": header +
			"  0.00    0.000001           2         3           read\n" +
			"  0.00    0.000001           2         3           read\n" +
			"100.00    0.013490           2         3           total\n",
	} {
		if _, err := parseStraceSummary(broken); err == nil {
			t.Errorf("%s: parsed without an error, so a broken measurement could pass as a zero", name)
		}
	}
}

// TestAC15PathCallListIsOneTheTracerKnows asks the installed strace about every name
// in the path list, one at a time.
//
// A name the tracer does not know is not a silent narrowing but a hard error, so a
// drift here would be noticed — as a failed measured run with the message `strace:
// invalid system call 'chmodat'`, which is true but arrives inside the million-file
// step and reads like a broken program. This test arrives in a fifth of a second and
// says which name it is. It is also the only place the list is checked against
// anything: strace's own class names and syscall names move between versions, and
// `%dir`, which this reader originally used, does not exist here at all.
func TestAC15PathCallListIsOneTheTracerKnows(t *testing.T) {
	straceBin, err := exec.LookPath("strace")
	if err != nil {
		t.Skipf("strace is not installed: %v", err)
	}
	for _, name := range strings.Split(ac15PathCalls, ",") {
		if out, err := exec.Command(straceBin, "-e", "trace="+name, "-c", "true").
			CombinedOutput(); err != nil {
			t.Errorf("%q is not a syscall this strace knows (%v): %s", name, err, out)
		}
	}
}
