package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The tests of refusal.go: which answers of a rename mean "the filesystem will not do
// this operation", and what the user gets for them. They are unit tests because the
// trigger is a filesystem that refuses RENAME_NOREPLACE, and none of the filesystems on
// the machine does that (measured 2026-11-30: every writable one moves to a free name and
// answers EEXIST to a taken one). AC-27 keeps the live half for stage 4, where a
// filesystem without rename2 can be built with privileges; what is proved here is the
// classification, the text, and -f.

func TestFilesystemRefusalIsNotACollision(t *testing.T) {
	// refusedByTheFilesystem is the border between "try the next name" and "stop": the
	// first pair is a taken name, which the suffix loop answers, and the second is a
	// filesystem that will not perform the rename at all, which it cannot answer (X-13).
	cases := []struct {
		errno syscall.Errno
		want  bool
	}{
		{syscall.EINVAL, true},
		{syscall.EOPNOTSUPP, true},
		{syscall.EEXIST, false},
		{syscall.ENOTEMPTY, false},
		{syscall.ENOENT, false},
		{syscall.ENOTDIR, false},
		{syscall.EACCES, false},
		{syscall.EROFS, false},
		{syscall.EISDIR, false},
		{syscall.EXDEV, false},
		{syscall.ENOSPC, false},
		{syscall.EBUSY, false},
		{syscall.ELOOP, false},
		{syscall.EPERM, false},
		{0, false},
	}
	for _, c := range cases {
		if got := refusedByTheFilesystem(c.errno); got != c.want {
			t.Errorf("refusedByTheFilesystem(%v) = %v, want %v", c.errno, got, c.want)
		}
	}
}

func TestFilesystemRefusalSaysWhichOperationWasRefused(t *testing.T) {
	// X-13: the text names the operation that was refused and quotes the kernel's answer.
	// It does not name the cause, because EINVAL is also the answer of a filesystem that
	// cannot encode the name (§8, vfat) — guessing the cause would read as a fact.
	// The errno stays reachable, because the journal and any later comparison read it and
	// not the message.
	cases := []struct {
		errno syscall.Errno
		want  string
	}{
		{syscall.EINVAL, `cannot move 'dir': filesystem refused the non-replacing rename (Invalid argument)`},
		{syscall.EOPNOTSUPP, `cannot move 'dir': filesystem refused the non-replacing rename (Operation not supported)`},
	}
	for _, c := range cases {
		err := refusedMoveError("dir", c.errno)
		if got := err.Error(); got != c.want {
			t.Errorf("Error() = %q, want %q", got, c.want)
		}
		if !errors.Is(err, c.errno) {
			t.Errorf("errors.Is(%v) = false, want the errno to stay reachable", c.errno)
		}
		if !err.moveRefused {
			t.Errorf("the refusal of %v is not marked as one, so -f would hide it", c.errno)
		}
	}
}

// The whole decision of a failed rename, as a table. The loop cannot be entered with these
// errnos on a machine whose filesystems all implement the flag, so the decision lives in
// renameVerdict and is walked here; the EACCES test below is what pins that the loop calls
// it with a real failure.
func TestRenameVerdictDecidesTheLoop(t *testing.T) {
	cases := []struct {
		errno    syscall.Errno
		retry    bool // the next suffix is the answer, not an error
		refused  bool // the X-13 class, the one -f must not hide
		wantText string
		hiddenF  bool // what -f does with it (FR-8)
	}{
		{syscall.EEXIST, true, false, "", false},
		{syscall.ENOTEMPTY, true, false, "", false},
		{syscall.EINVAL, false, true, "non-replacing rename", false},
		{syscall.EOPNOTSUPP, false, true, "non-replacing rename", false},
		{syscall.EACCES, false, false, "Permission denied", false},
		{syscall.EROFS, false, false, "Read-only file system", false},
		{syscall.ENOSPC, false, false, "No space left on device", false},
		{syscall.EISDIR, false, false, "Is a directory", false},
		{syscall.EXDEV, false, false, "Invalid cross-device link", false},
		// The object can disappear between the checks and the rename. That answer is
		// still "there was nothing here", and -f keeps hiding it the way `rm -f` does.
		{syscall.ENOENT, false, false, "No such file or directory", true},
		{syscall.ENOTDIR, false, false, "Not a directory", true},
	}
	o := newOptions()
	o.ignoreMissingFiles = true

	for _, c := range cases {
		retry, failure := renameVerdict("x", c.errno)
		if retry != c.retry {
			t.Errorf("renameVerdict(%v).retry = %v, want %v", c.errno, retry, c.retry)
		}
		if c.retry {
			if failure != nil {
				t.Errorf("renameVerdict(%v) retries with %v, want no error", c.errno, failure)
			}
			continue
		}
		var oe *operandError
		if !errors.As(failure, &oe) {
			t.Fatalf("renameVerdict(%v) = %v, want an *operandError", c.errno, failure)
		}
		if oe.moveRefused != c.refused {
			t.Errorf("renameVerdict(%v).moveRefused = %v, want %v", c.errno, oe.moveRefused, c.refused)
		}
		if !strings.Contains(failure.Error(), c.wantText) {
			t.Errorf("renameVerdict(%v) = %q, want it to say %q", c.errno, failure, c.wantText)
		}
		if c.refused && !strings.Contains(failure.Error(), "(") {
			t.Errorf("renameVerdict(%v) = %q, want the kernel's answer next to the operation", c.errno, failure)
		}
		if !errors.Is(failure, c.errno) {
			t.Errorf("renameVerdict(%v): errors.Is = false, want the errno reachable", c.errno)
		}
		if hidden, _ := hiddenByForce(failure, o); hidden != c.hiddenF {
			t.Errorf("renameVerdict(%v) hidden by -f = %v, want %v", c.errno, hidden, c.hiddenF)
		}
	}
}

// journalStates renders the states of a journal as one line, which is how a test wants to
// compare them: the sequence is the two-phase protocol, not any single record.
func journalStates(records []indexRecord) string {
	parts := make([]string, 0, len(records))
	for _, r := range records {
		parts = append(parts, r.State)
	}
	return strings.Join(parts, ",")
}

// A name in the basket can be taken by something that is not a moved object — the probe of
// FR-32 asks lstat, and a dangling symlink is a name that is taken even though nothing can
// be stat'd through it. The engine must move on to the next suffix and leave whatever stands
// on the taken name alone. This is the probe's door; the kernel's own answer to a name
// claimed between the probe and the rename is the other door, and it needs a race or a
// second process — the stage-4 tests own it, and the report of this substage says so.
func TestTakenNameIsSkippedAndLeftAlone(t *testing.T) {
	fixedMoveClock(t)
	e := newTestEngine(t, nil)
	src := filepath.Join(e.scratch, "x")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.dirs.uidPath, "261128112233-x")
	if err := os.Symlink("nowhere", link); err != nil {
		t.Fatal(err)
	}

	dst, err := e.s.moveOperand(src)
	if err != nil {
		t.Fatalf("moveOperand: %v", err)
	}
	if want := "261128112233-x-1"; !strings.HasSuffix(dst, want) {
		t.Errorf("moved to %q, want the next suffix %q", dst, want)
	}

	// The name that was taken kept whatever stood on it: the rename refused, it did not
	// overwrite (this is the whole promise of RENAME_NOREPLACE).
	target, err := os.Readlink(link)
	if err != nil {
		t.Errorf("the object on the taken name was replaced: Readlink: %v", err)
	} else if target != "nowhere" {
		t.Errorf("the object on the taken name changed: %q", target)
	}
	if names := e.basketNames(t); !strings.Contains(strings.Join(names, " "), "261128112233-x-1") {
		t.Errorf("basket = %v, want the object under the next suffix", names)
	}

	// The journal holds the two phases of the one move that happened: a name the probe
	// found taken is skipped before anything is written, so it leaves no staged record
	// behind (moveToBasket: a name that was never claimed never gets a journal line).
	// Two records, one object: staged, then trashed.
	records := e.journalRecords(t)
	if got := journalStates(records); got != "staged,trashed" {
		t.Errorf("journal states = %s, want staged,trashed", got)
	}
	if len(records) == 2 && records[0].ID != "261128112233-x-1" {
		t.Errorf("id = %q, want the name the object actually got", records[0].ID)
	}
}

func TestForceNeverHidesARefusedOperation(t *testing.T) {
	// FR-8, rev.16. The list was transcribed from `rm`, where EINVAL can only be the
	// answer to "is there something here"; the same errno from a rename is the answer to
	// "will you perform this operation", and hiding it under -f reports success over an
	// object that never moved.
	o := newOptions()
	o.ignoreMissingFiles = true

	hidden, operand := hiddenByForce(refusedMoveError("x", syscall.EINVAL), o)
	if !operand {
		t.Fatal("the refusal is not of the kind FR-8 reads, so it is reported over the wrong branch")
	}
	if hidden {
		t.Error("-f hides a rename the filesystem refused")
	}

	// The same option set still hides what really was not there: between the checks and
	// the rename the object can be gone, and that is the case remove.c wrote the list
	// for. Dropping it here would make `trash -f` fail where `rm -f` exits 0.
	for _, errno := range []syscall.Errno{syscall.ENOENT, syscall.ENOTDIR} {
		hidden, operand := hiddenByForce(&operandError{arg: "x", errno: errno}, o)
		if !operand || !hidden {
			t.Errorf("-f does not hide %v (%v, %v), want hidden", errno, hidden, operand)
		}
	}
}

// The failure tail of the move, with a rename that really fails. It is the closest
// reachable stand-in for the refusal of the flag: the branch under test is the code that
// turns a failed rename into the operand's answer, and the flag itself cannot be refused
// by any filesystem here. A refusal that swallowed every rename error, or a tail that
// lost the kernel's reason, fails here.
func TestMoveFailureKeepsTheKernelAnswerAndTheObject(t *testing.T) {
	fixedMoveClock(t)
	e := newTestEngine(t, nil)
	src := filepath.Join(e.scratch, "x")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The directory the object lives in stops accepting writes, so the source cannot be
	// unlinked from it. The basket is left writable on purpose: the journal has to open
	// and take its staged record, because the answer under test is the one the *rename*
	// produces, and a read-only basket fails one call earlier.
	if err := os.Chmod(e.scratch, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(e.scratch, 0o700); err != nil {
			t.Logf("chmod back %s: %v", e.scratch, err)
		}
	})

	_, err := e.s.moveOperand(src)
	if err == nil {
		t.Fatal("the move succeeded into a directory that refuses writes")
	}
	if !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("error = %v, want the kernel's reason", err)
	}
	if strings.Contains(err.Error(), "non-replacing rename") {
		t.Errorf("error = %v, want EACCES and not the refusal of the flag", err)
	}
	if !errors.Is(err, syscall.EACCES) {
		t.Errorf("errors.Is(%v) = false, want EACCES", err)
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("operand was touched: %v", err)
	}

	// FR-42: the attempt is a pair of records — the phase that was staged, then the
	// failure that closes it, with the reason. A tail that lost the kernel's reason would
	// leave --fsck a record that explains nothing.
	records := e.journalRecords(t)
	if len(records) != 2 {
		t.Fatalf("journal has %d records, want the staged/failed pair", len(records))
	}
	if records[0].State != stateStaged {
		t.Errorf("first record state = %q, want %q", records[0].State, stateStaged)
	}
	if records[1].State != stateError {
		t.Errorf("last record state = %q, want %q", records[1].State, stateError)
	}
	// The reason the journal carries is the OS error itself (the raw errno text, which is
	// what journalFailed records), not the refusal of the flag.
	if want := syscall.EACCES.Error(); !strings.Contains(records[1].Err, want) {
		t.Errorf("record err = %q, want it to name %q", records[1].Err, want)
	}
}

// AC-27, the half about a refusal with a journal failure on top of it. The branch in
// moveToBasket needs the index to break after it accepted the staged record, which nothing
// in the engine can be made to do from a test; the rule it composes is a function of two
// errors, and that is what is tested here — the errno of a refusal has to survive the
// journal complaint, and the operand's text has to stay in the message.
func TestAJournalFailureDoesNotSwallowTheRefusal(t *testing.T) {
	refusal := refusedMoveError("/mnt/dos/f", syscall.EINVAL)
	combined := journalFailureError(refusal, errors.New("index.jsonl: no space left on device"))

	if !errors.Is(combined, syscall.EINVAL) {
		t.Errorf("errors.Is(combined, EINVAL) = false, want true: %v", combined)
	}
	if errors.Is(combined, syscall.ENOENT) {
		t.Errorf("the combined error answers ENOENT: %v", combined)
	}

	var oe *operandError
	if !errors.As(combined, &oe) {
		t.Fatalf("errors.As did not find the operand error: %v", combined)
	}
	if oe.hiddenByForce() {
		t.Error("hiddenByForce = true for a refusal wrapped in a journal failure: -f would hide it")
	}

	want := "cannot move '/mnt/dos/f': filesystem refused the non-replacing rename (Invalid argument)" +
		" (and the index could not be updated: index.jsonl: no space left on device)"
	if combined.Error() != want {
		t.Errorf("combined error =\n%q\nwant\n%q", combined.Error(), want)
	}

	// The same rule for an ordinary failure: what the journal adds must not reorder the
	// message or drop the kernel's answer.
	plain := &operandError{arg: "/srv/f", errno: syscall.EACCES}
	if got := journalFailureError(plain, errors.New("closed")).Error(); !strings.HasPrefix(got, "cannot move '/srv/f': Permission denied (and the index") {
		t.Errorf("combined error for an ordinary failure = %q", got)
	}
}
