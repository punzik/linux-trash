package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
)

// The journal as a *byte* format: names that are not valid UTF-8 (M-1), damage that
// must not block the reader (M-3), the lock that serialises writers (FR-43, M-4a),
// and the link checks on the read side of FR-27. The happy-path round trip and the
// FR-41 field names live in index_test.go; this file is where the format stops being
// friendly.

// TestIndexPreservesBytesInNames is the M-1 regression. File names are byte strings
// (NFR-8), and encoding/json rewrites every byte it cannot decode as U+FFFD while
// *writing*: without byteString, a name from a latin-1 machine reached the journal
// as "caf\ufffd.txt" and --restore could never rebuild it. The journal is still JSON
// (FR-40) — the bytes are escaped, not smuggled.
func TestIndexPreservesBytesInNames(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()

	names := []string{
		"caf\xe9.txt",                      // latin-1, invalid UTF-8
		"\xff\xfe\x00head.bin",             // no encoding at all
		"\xc3\xa9-UTF8-\xc3\xa9.txt",       // valid UTF-8, must stay itself
		"plain.txt",                        // and plain ASCII
		"tab\tnewline\nquote\"back\\slash", // JSON's own escapes
		"\x01\x02 control",                 // control bytes
	}
	j, err := openIndex(d.uidFD, d.uid)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range names {
		src := filepath.Join(root, name)
		rec := sampleRecord(name, src, mustLstat(t, root))
		rec.GID = i
		if _, err := j.journalStaged(rec); err != nil {
			t.Fatalf("record %d (%q): %v", i, name, err)
		}
		if err := j.journalCommitted(rec, stateTrashed); err != nil {
			t.Fatalf("commit %d: %v", i, err)
		}
	}
	j.close()

	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Errorf("our own records were read as damage: %q", stderr.String())
	}
	for _, name := range names {
		rec, ok := got[name]
		if !ok {
			t.Errorf("record %q is missing; keys are %v", name, keysOf(got))
			continue
		}
		if string(rec.ID) != name {
			t.Errorf("id = %q, want the original bytes %q", string(rec.ID), name)
		}
		if string(rec.Src) != filepath.Join(root, name) {
			t.Errorf("src = %q, want %q", string(rec.Src), filepath.Join(root, name))
		}
	}

	// The file stays valid JSON, one object per line, and contains no replacement
	// character: the corruption is not merely visible, it is absent.
	raw, err := os.ReadFile(filepath.Join(d.uidPath, indexName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(string(raw), 0xFFFD) {
		t.Errorf("the journal contains U+FFFD:\n%s", raw)
	}
	for i, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		var probe map[string]any
		if err := json.Unmarshal([]byte(line), &probe); err != nil {
			t.Errorf("line %d is not valid JSON: %v", i+1, err)
		}
		if strings.ContainsAny(line, "\xc3\xa9") && i < len(names) {
			// Non-ASCII bytes must be escaped, never written raw.
			t.Errorf("line %d carries raw non-ASCII bytes: %s", i+1, line)
		}
	}
}

func keysOf(m map[string]indexRecord) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestIndexLongBrokenLineDoesNotBlockTheReader is the M-3 regression: a journal with
// one 2 MiB line of garbage used to become unreadable as a whole
// ("bufio.Scanner: token too long"), which is exactly what FR-44 forbids — one bad
// line costs one record.
func TestIndexLongBrokenLineDoesNotBlockTheReader(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	path := filepath.Join(d.uidPath, indexName)

	var body strings.Builder
	for _, id := range []string{"first", "second"} {
		rec := indexRecord{V: 1, ID: byteString(id), Src: byteString("/x/" + id),
			State: stateTrashed, UTC: "2026-01-01T00:00:00Z", Mode: "0644", Type: "file"}
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		body.Write(line)
		body.WriteByte('\n')
	}
	body.WriteString(strings.Repeat("x", 2*1024*1024))
	body.WriteByte('\n')
	body.WriteString(`{"v":1,"id":"third","src":"/x/third","state":"trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1}` + "\n")

	// Written the way the journal is written: appending, never truncating.
	fd, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, indexFileMode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fd.WriteString(body.String()); err != nil {
		t.Fatal(err)
	}
	fd.Close()

	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatalf("a long broken line blocked the whole journal: %v", err)
	}
	for _, id := range []string{"first", "second", "third"} {
		if _, ok := got[id]; !ok {
			t.Errorf("record %q was lost with the broken line: %v", id, keysOf(got))
		}
	}
	if !strings.Contains(stderr.String(), "skipping malformed line 3") {
		t.Errorf("diagnostics = %q, want the FR-44 message naming line 3", stderr.String())
	}
}

// TestIndexLockIsHeldWhileTheJournalIsOpen is the M-4a regression: the concurrency
// test cannot see a missing flock, because one O_APPEND write of a short record is
// atomic anyway. This one asks the question directly — can anybody else take the
// lock while we hold it, and is it free again afterwards (FR-43)?
func TestIndexLockIsHeldWhileTheJournalIsOpen(t *testing.T) {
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

	other, err := openatReadOnly(d.uidFD, indexName)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(other)
	if err := syscall.Flock(other, syscall.LOCK_EX|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		t.Errorf("a second writer took the journal lock while it was held: err = %v", err)
	}
	j.close()
	if err := syscall.Flock(other, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lock was not released with the descriptor: %v", err)
	}
}

// TestIndexRefusesASymlinkedJournalOnRead is the other half of FR-27: the reader must
// not follow a link either. O_NOFOLLOW in the read path had no negative test, so
// removing it kept the suite green.
func TestIndexRefusesASymlinkedJournalOnRead(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	// A real journal, then the component replaced by a link to a copy of it.
	j, err := openIndex(d.uidFD, d.uid)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.journalCommitted(sampleRecord("id", filepath.Join(root, "x"), mustLstat(t, root)), stateTrashed); err != nil {
		t.Fatal(err)
	}
	j.close()

	path := filepath.Join(d.uidPath, indexName)
	target := filepath.Join(root, "copy.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if got, err := readIndex(d.uidFD, &stderr); err == nil {
		t.Errorf("the reader followed a symbolic link to the journal: %+v", got)
	}
}

// TestIndexBlankLineIsReported is the minor-2 regression: FR-44 dictates the message
// for every line that did not parse, and --fsck counts those messages. A blank line
// did not parse.
func TestIndexBlankLineIsReported(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	path := filepath.Join(d.uidPath, indexName)
	body := "\n" + `{"v":1,"id":"a","src":"/x/a","state":"trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1}` + "\n   \n"
	if err := os.WriteFile(path, []byte(body), indexFileMode); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("%d records, want the one intact record", len(got))
	}
	for _, want := range []string{"skipping malformed line 1", "skipping malformed line 3"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("diagnostics %q do not contain %q", stderr.String(), want)
		}
	}
}

// TestIndexRefusesAnIDWithASeparator is note N-g: an id becomes one path component
// under <uid>/ in stages 1c and 3, so a journal line naming "a/b" must not reach the
// caller as if it were an entry.
func TestIndexRefusesAnIDWithASeparator(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	path := filepath.Join(d.uidPath, indexName)
	body := `{"v":1,"id":"../../escape","src":"/x","state":"trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1}` + "\n"
	if err := os.WriteFile(path, []byte(body), indexFileMode); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("an id with a separator was accepted: %v", got)
	}
	if !strings.Contains(stderr.String(), "skipping malformed line 1") {
		t.Errorf("diagnostics = %q, want the FR-44 message", stderr.String())
	}
}

// TestIndexRefusesADotAsAnID is D3-13: `.` and `..` are not names of objects, they are the
// directory itself and its parent, so a record holding one cannot describe anything that
// exists. The reader is where this ends, not the three places that use the id: `--list`
// would otherwise print the parent directory as a missing object, and `--restore` renames
// by id, so such a record is the shortest path from a damaged journal to a write outside
// the basket.
func TestIndexRefusesADotAsAnID(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	var body string
	for _, id := range []string{".", ".."} {
		body += `{"v":1,"id":"` + id + `","src":"/x","state":"trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1}` + "\n"
	}
	if err := os.WriteFile(filepath.Join(d.uidPath, indexName), []byte(body), indexFileMode); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("a dot id was accepted: %v", got)
	}
	for _, line := range []string{"skipping malformed line 1", "skipping malformed line 2"} {
		if !strings.Contains(stderr.String(), line) {
			t.Errorf("diagnostics = %q, want %q", stderr.String(), line)
		}
	}
}

// TestIndexRecordsTheObjectUIDIncludingZero is the minor-1 regression: the writer used
// to replace UID == 0 with its own uid, so a root-owned operand recorded uid=1000 —
// a uid/gid pair no lstat produces (FR-41).
func TestIndexRecordsTheObjectUIDIncludingZero(t *testing.T) {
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
	rec := sampleRecord("rooted", filepath.Join(root, "rooted"), mustLstat(t, root))
	rec.UID, rec.GID = 0, 4242
	if err := j.journalCommitted(rec, stateTrashed); err != nil {
		t.Fatal(err)
	}
	j.close()

	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if got["rooted"].UID != 0 {
		t.Errorf("uid = %d, want the 0 that was recorded (the writer must not default it)", got["rooted"].UID)
	}
	if got["rooted"].GID != 4242 {
		t.Errorf("gid = %d, want 4242", got["rooted"].GID)
	}
}

// TestIndexUnterminatedRecordAtBufferBoundary is note N-c: the branch where the last
// record arrives together with io.EOF is only reachable when the line ends up at a
// buffer boundary, so it is pinned at exactly 4096 bytes rather than left to whichever
// length the other fixtures happen to have.
func TestIndexUnterminatedRecordAtBufferBoundary(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	path := filepath.Join(d.uidPath, indexName)

	headPrefix := `{"v":1,"id":"tail","src":"/x/`
	tail := headPrefix + strings.Repeat("y", 4096-len(headPrefix)-len(`","state":"staged"}`)) + `","state":"staged"}`
	body := `{"v":1,"id":"head","src":"/x/head","state":"trashed","utc":"2026-01-01T00:00:00Z","uid":1,"gid":1,"mode":"0644","type":"file","size":1,"dev":1,"ino":1,"nlink":1}` + "\n" + tail
	if len(tail) != 4096 {
		t.Fatalf("the unterminated record is %d bytes, want exactly 4096", len(tail))
	}
	if err := os.WriteFile(path, []byte(body), indexFileMode); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, err := readIndex(d.uidFD, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if got["head"].State != stateTrashed {
		t.Errorf("the record before the boundary was lost: %+v", got["head"])
	}
	if got["tail"].State != stateStaged {
		t.Errorf("the unterminated record at the buffer boundary was lost: %v (%v)", got["tail"], stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("a complete record without a newline is not damage: %q", stderr.String())
	}
}
