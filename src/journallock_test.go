package main

import (
	"os"
	"path/filepath"
	"strings"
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
