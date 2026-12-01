package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The journal (FR-40..FR-44): what a record looks like on disk, what a crash
// leaves behind, and what a lock is worth. Everything is written under
// t.TempDir() through the same descriptors the engine uses.

// fixedJournalClock makes the stamped time predictable; trashTime is the one mutable
// global in the program (NFR-9), which is what makes this possible.
func fixedJournalClock(t *testing.T, when time.Time) {
	t.Helper()
	old := trashTime
	trashTime = func() time.Time { return when }
	t.Cleanup(func() { trashTime = old })
}

// sampleRecord is the record of one ordinary file, as the move engine would build
// it from lstat.
func sampleRecord(id, src string, st syscall.Stat_t) indexRecord {
	return indexRecord{
		ID:    byteString(id),
		Src:   byteString(src),
		UID:   int(st.Uid),
		GID:   int(st.Gid),
		Mode:  formatMode(uint32(st.Mode)),
		Type:  "file",
		Size:  st.Size,
		Dev:   st.Dev,
		Ino:   st.Ino,
		Nlink: uint64(st.Nlink),
	}
}

func TestIndexRoundTrip(t *testing.T) {
	utc := time.Date(2026, 11, 27, 8, 9, 10, 0, time.UTC)
	fixedJournalClock(t, utc)
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()

	src := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(src, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := mustLstat(t, src)

	j, err := openIndex(d.uidFD, d.uid)
	if err != nil {
		t.Fatalf("openIndex: %v", err)
	}
	rec, err := j.journalStaged(sampleRecord("261127080910-notes.txt", src, st))
	if err != nil {
		t.Fatalf("journalStaged: %v", err)
	}
	if err := j.journalCommitted(rec, stateTrashed); err != nil {
		t.Fatalf("journalCommitted: %v", err)
	}
	j.close()

	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatalf("readIndex: %v", err)
	}
	if stderr.Len() != 0 {
		t.Errorf("a clean journal produced diagnostics: %q", stderr.String())
	}
	if len(got) != 1 {
		t.Fatalf("%d records, want the state of one id: %+v", len(got), got)
	}
	rec = got["261127080910-notes.txt"]
	if rec.State != stateTrashed {
		t.Errorf("state = %q, want %q (the last record wins)", rec.State, stateTrashed)
	}
	// FR-41: the fields the format promises, in the form it promises.
	if rec.V != indexSchemaVersion {
		t.Errorf("v = %d, want %d", rec.V, indexSchemaVersion)
	}
	if string(rec.Src) != src {
		t.Errorf("src = %q, want %q", string(rec.Src), src)
	}
	if rec.UTC != "2026-11-27T08:09:10Z" {
		t.Errorf("utc = %q, want RFC 3339 in Z", rec.UTC)
	}
	if rec.UID != d.uid {
		t.Errorf("uid = %d, want %d", rec.UID, d.uid)
	}
	if rec.Mode != formatMode(uint32(st.Mode)) {
		t.Errorf("mode = %q, want %q", rec.Mode, formatMode(uint32(st.Mode)))
	}
	if rec.Dev != st.Dev || rec.Ino != st.Ino || rec.Size != st.Size {
		t.Errorf("dev/ino/size = %d/%d/%d, want %d/%d/%d",
			rec.Dev, rec.Ino, rec.Size, st.Dev, st.Ino, st.Size)
	}
	if rec.Err != "" {
		t.Errorf("a successful move recorded err = %q", rec.Err)
	}

	// The file on disk is JSON Lines: one object per line, nothing else (FR-40).
	raw, err := os.ReadFile(filepath.Join(d.uidPath, indexName))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines, want two records:\n%s", len(lines), raw)
	}
	for i, line := range lines {
		var probe map[string]any
		if err := json.Unmarshal([]byte(line), &probe); err != nil {
			t.Errorf("line %d is not a JSON object: %v", i+1, err)
		}
	}
}

// TestIndexCrashBetweenPhasesKeepsTheStagedRecord is FR-42 read from the side that
// matters: a process that died after the staged record and before the committed one
// must leave a description of the move that is still readable, with the full src.
// The staged record is what --restore has to work with after a power loss (AC-14).
func TestIndexCrashBetweenPhasesKeepsTheStagedRecord(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	src := filepath.Join(root, "important.db")
	if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := openIndex(d.uidFD, d.uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.journalStaged(sampleRecord("261127080910-important.db", src, mustLstat(t, src))); err != nil {
		t.Fatal(err)
	}
	// No committed record: this is where the process would have died. The descriptor
	// is closed the way an aborted run closes it.
	j.close()

	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatalf("a journal with only a staged record must still read: %v", err)
	}
	rec, ok := got["261127080910-important.db"]
	if !ok {
		t.Fatalf("the staged record is gone: %+v", got)
	}
	if rec.State != stateStaged {
		t.Errorf("state = %q, want %q", rec.State, stateStaged)
	}
	if string(rec.Src) != src {
		t.Errorf("src = %q, want the full original path %q", string(rec.Src), src)
	}
	if stderr.Len() != 0 {
		t.Errorf("a staged record is not damage: %q", stderr.String())
	}
	// The payload never left the working tree, so it is still where src says.
	raw, err := os.ReadFile(src)
	if err != nil || string(raw) != "payload" {
		t.Errorf("the operand is not where the staged record says it is: %q, %v", raw, err)
	}
}

// TestIndexModeIsExactUnderUmask needs a umask that can actually bite: a mask of 0077
// leaves 0600 untouched, so the old version of this test passed with fchmod removed.
// 0600 masks the file's own bits away, and only the explicit fchmod brings them back
// (M-4b).
func TestIndexModeIsExactUnderUmask(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	// The mask is raised only around the creation itself: t.TempDir() and everything
	// else in the test would otherwise be built with it, and a umask of 0600 does not
	// even let the test create its own directory.
	old := syscall.Umask(0o600)
	j, err := openIndex(d.uidFD, d.uid)
	syscall.Umask(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.journalCommitted(sampleRecord("id", filepath.Join(root, "x"), mustLstat(t, root)), stateStaged); err != nil {
		t.Fatal(err)
	}
	j.close()
	st := mustLstat(t, filepath.Join(d.uidPath, indexName))
	if st.Mode&0o777 != indexFileMode {
		t.Errorf("%s mode = %o, want 600 under a umask of 600", indexName, st.Mode&0o777)
	}
}

// TestIndexFailureRecordsTheReason is the half of FR-42 that tells --list the file
// never moved, and the half of AC-14 that a crash test reads.
func TestIndexFailureRecordsTheReason(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	j, err := openIndex(d.uidFD, d.uid)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := j.journalStaged(sampleRecord("id", filepath.Join(root, "x"), mustLstat(t, root)))
	if err != nil {
		t.Fatal(err)
	}
	if err := j.journalFailed(rec, syscall.EXDEV); err != nil {
		t.Fatal(err)
	}
	j.close()

	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if got["id"].State != stateError {
		t.Errorf("state = %q, want error", got["id"].State)
	}
	if got["id"].Err != "invalid cross-device link" {
		t.Errorf("err = %q, want the OS reason", got["id"].Err)
	}
}

// TestIndexLastRecordWinsAndUnknownFieldsAreIgnored covers FR-44's rule and
// FR-40's forward compatibility, both by reading a journal written by hand — which
// is the point: an older program must be able to read a newer file.
func TestIndexLastRecordWinsAndUnknownFieldsAreIgnored(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	path := filepath.Join(d.uidPath, indexName)
	body := `{"v":1,"id":"a","src":"/x/a","state":"staged","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1}` + "\n" +
		`{"v":1,"id":"a","src":"/x/a","state":"restored","utc":"2026-01-02T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1,"future_field":{"a":[1,2]}}` + "\n"
	if err := os.WriteFile(path, []byte(body), indexFileMode); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Errorf("an unknown field was treated as damage: %q", stderr.String())
	}
	if got["a"].State != stateRestored {
		t.Errorf("state = %q, want the last record's %q", got["a"].State, stateRestored)
	}
}

// TestIndexSkipsMalformedLines is FR-44: one bad line costs one record, the message
// names the line number, and the rest of the file is still read.
func TestIndexSkipsMalformedLines(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	path := filepath.Join(d.uidPath, indexName)
	body := `{"v":1,"id":"good","src":"/x/good","state":"trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1}` + "\n" +
		`not json at all` + "\n" +
		`{"v":1,"src":"/x/no-id","state":"trashed"}` + "\n" +
		`{"v":1,"id":"tail","src":"/x/tail","state":"staged"` // truncated by a crash, no newline
	if err := os.WriteFile(path, []byte(body), indexFileMode); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatalf("a damaged journal blocked the reader: %v", err)
	}
	if got["good"].State != stateTrashed {
		t.Errorf("the intact record was lost: %+v", got["good"])
	}
	msg := stderr.String()
	for _, want := range []string{"skipping malformed line 2", "skipping malformed line 3", "skipping malformed line 4"} {
		if !strings.Contains(msg, want) {
			t.Errorf("diagnostics %q do not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "line 1") {
		t.Errorf("the intact line was reported: %q", msg)
	}
}

func TestReadIndexWithNoJournal(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatalf("an empty basket is not an error: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("%d records read from a basket that never held anything", len(got))
	}
	if stderr.Len() != 0 {
		t.Errorf("diagnostics on an empty basket: %q", stderr.String())
	}
}

// TestIndexWritersAreSerialisedByFlock is the AC-15 half that can run in stage 1b:
// ten writers, each with its own descriptor, must not lose records or interleave
// them. flock is per open file description, so ten descriptors in one process
// contend exactly as ten processes would.
func TestIndexWritersAreSerialisedByFlock(t *testing.T) {
	const writers = 10
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()

	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			j, err := openIndex(d.uidFD, d.uid)
			if err != nil {
				errs <- err
				return
			}
			defer j.close()
			rec := sampleRecord("id-"+strconv.Itoa(i), filepath.Join(root, "f"+strconv.Itoa(i)), mustLstat(t, root))
			rec.GID = i // a per-writer value, to see an interleaved line
			if err := j.journalCommitted(rec, stateTrashed); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a writer failed: %v", err)
	}

	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Errorf("torn lines were parsed as damage: %q", stderr.String())
	}
	if len(got) != writers {
		t.Fatalf("%d ids read, want %d: %v", len(got), writers, got)
	}
	for i := 0; i < writers; i++ {
		id := "id-" + strconv.Itoa(i)
		if rec, ok := got[id]; !ok {
			t.Errorf("record %q was lost", id)
		} else if rec.GID != i {
			t.Errorf("record %q has gid %d: a line from two writers", id, rec.GID)
		}
	}
}

// TestIndexRefusesASymlinkedJournal is FR-27 on the one regular file inside the
// basket: the journal must not become a window into another file.
func TestIndexRefusesASymlinkedJournal(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	away := filepath.Join(root, "elsewhere")
	if err := os.WriteFile(away, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(away, filepath.Join(d.uidPath, indexName)); err != nil {
		t.Fatal(err)
	}
	if _, err := openIndex(d.uidFD, d.uid); err == nil {
		t.Error("a symbolic link was accepted as the journal")
	}
	// The target must be untouched, which also proves no O_TRUNC slipped in.
	raw, err := os.ReadFile(away)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "x\n" {
		t.Errorf("the link target was written to: %q", raw)
	}
}

func TestFormatMode(t *testing.T) {
	for _, tc := range []struct {
		mode uint32
		want string
	}{
		{0o644, "0644"},
		{0o1777, "01777"},
		{0, "0000"},
	} {
		if got := formatMode(tc.mode); got != tc.want {
			t.Errorf("formatMode(%o) = %q, want %q", tc.mode, got, tc.want)
		}
	}
}

// TestIndexRecordFieldNames pins the JSON spelling of FR-41: the names are a
// storage format, and renaming one silently loses the history of older journals.
func TestIndexRecordFieldNames(t *testing.T) {
	raw, err := json.Marshal(indexRecord{V: 1, ID: "i", Src: "/s", State: stateTrashed,
		UTC: "2026-01-01T00:00:00Z", UID: 1, GID: 1, Mode: "0644", Type: "file",
		Size: 2, Dev: 3, Ino: 4, Nlink: 1, Err: "boom"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{"v", "id", "src", "state", "utc", "uid", "gid", "mode", "type",
		"size", "dev", "ino", "nlink", "err"}
	if len(fields) != len(want) {
		t.Errorf("%d fields, want %d: %s", len(fields), len(want), raw)
	}
	for _, name := range want {
		if _, ok := fields[name]; !ok {
			t.Errorf("FR-41 field %q is missing from %s", name, raw)
		}
	}
	// The state names are part of the format too.
	for _, state := range []string{stateStaged, stateTrashed, stateRestored, statePurged,
		stateMissing, stateError} {
		if !strings.Contains(fmt.Sprintf("%q", []string{state}), state) {
			t.Errorf("state %q is unusable", state)
		}
	}
}

// A journal that refuses the write answers with the one sentence §8 defines for it,
// because that sentence is how the user learns the move was refused (or left staged)
// for a reason inside the trash directory and not in the arguments.
func TestJournalWriteFailureUsesTheSectionEightSentence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, indexName)
	if err := os.WriteFile(path, []byte{}, indexFileMode); err != nil {
		t.Fatal(err)
	}
	// Opened for reading: the write below fails the way a full device fails, with an
	// errno the caller cannot ignore.
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(fd)
	j := &indexJournal{fd: fd, now: time.Now}
	err = j.append(indexRecord{ID: "x", State: stateStaged})
	if err == nil {
		t.Fatal("append succeeded on a journal opened for reading")
	}
	if !strings.HasPrefix(err.Error(), "cannot write trash index: ") {
		t.Errorf("error = %q, want the §8 sentence", err.Error())
	}
}
