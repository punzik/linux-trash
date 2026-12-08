package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAC14aStagedRecordSurvivesAnUnterminatedJournalTail(t *testing.T) {
	for _, tc := range []struct {
		name       string
		malformed  bool
		terminated bool
	}{
		{name: "torn", malformed: true},
		{name: "complete without newline"},
		{name: "complete with newline", terminated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			d, err := openTrashDirs(root)
			if err != nil {
				t.Fatal(err)
			}
			defer d.close()

			old := trashedRecord("older-object", filepath.Join(root, "older"), "2026-12-08T10:00:00Z")
			tail, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if tc.malformed {
				tail = tail[:len(tail)-1] // bytes left by a partial write
			}
			if tc.terminated {
				tail = append(tail, '\n')
			}
			index := filepath.Join(d.uidPath, indexName)
			if err := os.WriteFile(index, tail, indexFileMode); err != nil {
				t.Fatal(err)
			}

			const name, id = "source", "new-object"
			src := filepath.Join(root, name)
			if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			j, err := openIndex(d.uidFD, d.uid)
			if err != nil {
				t.Fatal(err)
			}
			defer j.close()
			if _, err := j.journalStaged(sampleRecord(id, src, mustLstat(t, src))); err != nil {
				t.Fatal(err)
			}
			if err := renameNoReplace(d.rootFD, name, d.uidFD, id); err != nil {
				t.Fatal(err)
			}
			// Simulate stopping here: the source has moved, but there is no commit.
			j.close()

			raw, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			suffix, ok := bytes.CutPrefix(raw, tail)
			if !ok {
				t.Fatal("append changed the existing journal bytes")
			}
			if !tc.terminated {
				suffix, ok = bytes.CutPrefix(suffix, []byte{'\n'})
				if !ok {
					t.Fatal("append did not separate the unterminated line")
				}
			}
			if len(suffix) == 0 || suffix[0] != '{' || bytes.Count(suffix, []byte{'\n'}) != 1 || suffix[len(suffix)-1] != '\n' {
				t.Fatalf("expected exactly one new JSONL record, got %q", suffix)
			}
			var stderr bytes.Buffer
			got, err := readIndex(d.uidFD, &stderr)
			if err != nil {
				t.Fatal(err)
			}
			if rec := got[id]; rec.State != stateStaged || string(rec.Src) != src {
				t.Errorf("the only recovery record for the moved object is missing or incorrect: %+v", rec)
			}
			if tc.malformed {
				if _, ok := got[string(old.ID)]; ok || stderr.String() != "trash: index: skipping malformed line 1\n" {
					t.Errorf("torn line was not reported separately: %v, %q", got, stderr.String())
				}
			} else if rec := got[string(old.ID)]; rec.State != stateTrashed || rec.Src != old.Src || stderr.Len() != 0 {
				t.Errorf("older record was not preserved: %+v, %q", rec, stderr.String())
			}
			if payload, err := os.ReadFile(filepath.Join(d.uidPath, id)); err != nil || string(payload) != "payload" {
				t.Errorf("basket payload = %q, %v", payload, err)
			}
		})
	}
}

func TestJournalRefusesToAppendIfItCannotInspectTheTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), indexName)
	tail := []byte("{")
	if err := os.WriteFile(path, tail, indexFileMode); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	j := &indexJournal{fd: fd, now: time.Now}
	defer j.close()
	if err := flockExclusive(fd); err != nil {
		t.Fatal(err)
	}
	if _, err := j.journalStaged(indexRecord{ID: "next"}); !errors.Is(err, syscall.EBADF) {
		t.Errorf("staged write with an unreadable tail: %v, want EBADF", err)
	}
	if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, tail) {
		t.Errorf("append on an unreadable tail changed the journal: %q, %v", raw, err)
	}
}
