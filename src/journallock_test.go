package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The lock of the journal under the compaction of FR-45 (D3-39): the lock is on the
// file, not on the name, and the compaction is the one place that renames the name.
// These tests hold both halves — the comparison itself and the interleave it exists
// for — away from index_test.go's NFR-9 ceiling.

// TestJournalIsNamed is the comparison lockNamedJournal retries on: the descriptor
// of the journal and the file the name points at are the same file, until something
// renames the name — which only the compaction of FR-45 does, and only under the
// flock the comparison itself is taken under.
func TestJournalIsNamed(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	j, err := openIndex(d.uidFD, d.uid)
	if err != nil {
		t.Fatalf("openIndex: %v", err)
	}
	j.close()

	fd, err := openatJournal(d.uidFD, indexName)
	if err != nil {
		t.Fatalf("openatJournal: %v", err)
	}
	defer closeFD(fd)
	if err := journalIsNamed(d.uidFD, fd); err != nil {
		t.Errorf("the named journal is not named: %v", err)
	}

	// The name moves under the descriptor: gone first, then a different file.
	if err := os.Rename(filepath.Join(d.uidPath, indexName), filepath.Join(d.uidPath, "old")); err != nil {
		t.Fatal(err)
	}
	if err := journalIsNamed(d.uidFD, fd); err == nil {
		t.Error("a descriptor of a detached file is reported as the named journal")
	}
	if err := os.WriteFile(filepath.Join(d.uidPath, indexName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := journalIsNamed(d.uidFD, fd); err != errJournalRenamed {
		t.Errorf("journalIsNamed = %v, want errJournalRenamed", err)
	}
}

// TestOpenIndexLandsOnTheJournalTheNamePointsAt is the FR-43 side of the compaction
// swap (D3-39): the lock is on the file, not on the name, so an opener that got
// there before --fsck --compact renamed the journal must not append its record to
// the detached old inode — the object would survive and the record would be lost.
// The test builds exactly that interleave: the compaction holds the lock, the opener
// is blocked on the flock, the name is swapped, the compaction releases — and the
// record the opener writes must land in the file the name points at.
func TestOpenIndexLandsOnTheJournalTheNamePointsAt(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	j0, err := openIndex(d.uidFD, d.uid)
	if err != nil {
		t.Fatalf("openIndex: %v", err)
	}
	j0.close()

	// The compaction takes the lock on the current journal.
	compactFD, err := openatJournal(d.uidFD, indexName)
	if err != nil {
		t.Fatalf("openatJournal: %v", err)
	}
	if err := flockExclusive(compactFD); err != nil {
		t.Fatalf("flockExclusive: %v", err)
	}

	// The mover's opener starts and blocks on the flock the compaction holds.
	type opened struct {
		j   *indexJournal
		err error
	}
	ch := make(chan opened, 1)
	go func() {
		j, err := openIndex(d.uidFD, d.uid)
		ch <- opened{j, err}
	}()
	// The open and the flock are two syscalls of microseconds each; the wait is
	// what makes the interleave deterministic instead of likely.
	time.Sleep(100 * time.Millisecond)

	// The compaction commits its swap under the lock: a new file takes the name.
	tmpFD, err := openatTemp(d.uidFD, "index.jsonl.compact")
	if err != nil {
		t.Fatalf("openatTemp: %v", err)
	}
	if err := fsyncFD(tmpFD); err != nil {
		t.Fatalf("fsyncFD: %v", err)
	}
	closeFD(tmpFD)
	if err := renameOverwrite(d.uidFD, "index.jsonl.compact", indexName); err != nil {
		t.Fatalf("renameOverwrite: %v", err)
	}

	// The compaction releases; the blocked opener now locks — and must find out
	// the name is no longer on the file it locked.
	closeFD(compactFD)
	got := <-ch
	if got.err != nil {
		t.Fatalf("openIndex: %v", got.err)
	}
	j := got.j
	defer j.close()

	rec := indexRecord{
		V: indexSchemaVersion, ID: byteString("261127080910-notes.txt"),
		Src: byteString("/x/notes.txt"), State: stateTrashed,
		UTC: "2026-01-01T00:00:00Z", UID: d.uid, GID: os.Getgid(),
		Mode: "0644", Type: "file",
	}
	if err := j.append(rec); err != nil {
		t.Fatalf("append: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(d.uidPath, indexName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "notes.txt") {
		t.Errorf("the record was appended to the detached old inode; the journal at the name holds %q", raw)
	}
}

// purgeLockChildEnv marks the child process of the test below; the id of the fixture
// record is a constant both halves name, because the parent puts it in the journal and
// the child purges it.
const (
	purgeLockChildEnv = "TRASH_TEST_PURGE_LOCK_CHILD"
	purgeLockID       = "260101000000-lockme"
)

// TestPurgeHoldsTheJournalLockAcrossTheQuestion pins D3-22's holding at the one
// deterministic parking point: the journal is opened under the flock before the D3-3
// question, so the numbers the user answers about are the numbers the run acts on.
// Moving `defer journal.close()` above the question would release the lock while the
// question is blocked, and every other test would stay green — this is the test that
// notices: a child --purge is held at the question by its stdin, and a non-blocking
// lock attempt from the parent must keep failing until the answer is given. The
// deletions themselves run under the same lock by construction (nothing releases it
// until the mode returns); after the answer the parent only judges the run's end —
// lock released, object gone, record settled — because a lock sample taken while the
// child is still alive but the mode has returned would be a legitimate miss.
func TestPurgeHoldsTheJournalLockAcrossTheQuestion(t *testing.T) {
	if os.Getenv(purgeLockChildEnv) == "1" {
		runPurgeLockChild(t)
		return
	}
	if os.Getenv(purgeLockChildEnv) != "" {
		t.Fatalf("%s is set to something this test did not set: %q", purgeLockChildEnv, os.Getenv(purgeLockChildEnv))
	}

	scratch := t.TempDir()
	root := canonicalPath(t, scratch)
	var st syscall.Stat_t
	if err := syscall.Stat(root, &st); err != nil {
		t.Fatal(err)
	}
	// The table is set before the basket override, so the parent resolves its basket
	// the way the child does: the synthetic root, not the real one.
	table := writeMountInfoFile(t, parityMountTable(t, root, st.Dev))
	t.Setenv("TRASH_MOUNTINFO", table)
	// The basket fixture is built by hand under the override name: the child resolves
	// its basket the same way — root from the table, name from the environment — and
	// the modes match what the engine sets (FR-25), because the FR-26 checks read the
	// bits.
	name := "trash-4clock-" + strconv.Itoa(os.Getpid())
	t.Setenv(trashDirNameVar, name)
	basket := filepath.Join(scratch, name)
	uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))
	for _, mk := range []struct {
		path string
		mode uint32
	}{
		{basket, trashRootMode},
		{uidDir, perUserMode},
	} {
		if err := os.Mkdir(mk.path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Chmod(mk.path, mk.mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(basket); err != nil {
			t.Logf("cleanup %s: %v", basket, err)
		}
	})

	// The object is in the basket and the record in the journal: a completed move
	// --purge is allowed to delete.
	if err := os.WriteFile(filepath.Join(uidDir, purgeLockID), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	appendJournalRecord(t, uidDir, purgeLockID, stateTrashed, filepath.Join(scratch, "src.txt"))

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// The child is held at the question by the pipe: nothing writes to it until the
	// parent has seen the lock.
	cmd := exec.Command(os.Args[0], "-test.run", "^TestPurgeHoldsTheJournalLockAcrossTheQuestion$", "-test.v", "true")
	cmd.Dir = scratch
	cmd.Stdin = pr
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"),
		"TRASH_MOUNTINFO=" + table,
		trashDirNameVar + "=" + filepath.Base(basket),
		purgeLockChildEnv + "=1"}
	out := new(bytes.Buffer)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	journalPath := filepath.Join(uidDir, indexName)
	deadline := time.Now().Add(10 * time.Second)
	var lockFD *os.File
	for {
		select {
		case err := <-done:
			t.Fatalf("the child finished before it asked anything: %v\n%s", err, out.String())
		default:
		}
		f, err := os.Open(journalPath)
		if err != nil {
			t.Fatalf("open the journal: %v", err)
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == syscall.EWOULDBLOCK:
			lockFD = f
		case err != nil:
			t.Fatalf("flock of %s: %v", journalPath, err)
		default:
			f.Close()
		}
		if lockFD != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the --purge child never held the journal lock while asking (D3-22)")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The answer releases the child: yes, and the deletions run under the lock.
	if _, err := pw.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	pr.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the child failed: %v\n%s", err, out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the child did not finish after the answer")
	}

	// The lock is released when the run ends, and the deletion happened: the object
	// is gone and the record is settled.
	err = syscall.Flock(int(lockFD.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		t.Errorf("the journal lock is still held after the run: %v", err)
	} else {
		syscall.Flock(int(lockFD.Fd()), syscall.LOCK_UN)
	}
	lockFD.Close()
	if _, err := lstatPath(filepath.Join(uidDir, purgeLockID)); !os.IsNotExist(err) {
		t.Errorf("the purged object is still in the basket (lstat: %v)", err)
	}
	for _, rec := range readJournalRecords(t, uidDir) {
		if string(rec.ID) == purgeLockID && rec.State != statePurged {
			t.Errorf("the record of the purged object ends in %q, want %q", rec.State, statePurged)
		}
	}
}

// runPurgeLockChild is the body of the test in the child process: a --purge run whose
// stdin is the parent's pipe, so it blocks at the D3-3 question with the lock in hand.
// The hidden FR-58 option forges the terminal answer the question requires, which is
// what lets a pipe stand in for a terminal here.
func runPurgeLockChild(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"--purge", "---presume-input-tty", purgeLockID}, os.Stdin, &out, &errOut)
	if code != exitOK {
		t.Fatalf("the purge run exited %d, want %d: stdout %q, stderr %q", code, exitOK, out.String(), errOut.String())
	}
}
