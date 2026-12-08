package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAC22CompactDropsEntireSettledHistory(t *testing.T) {
	for _, tc := range []struct {
		state string
		args  func(string) []string
	}{
		{stateRestored, func(id string) []string { return []string{"--restore=" + id} }},
		{statePurged, func(id string) []string { return []string{"--purge", "-f", id} }},
	} {
		t.Run(tc.state, func(t *testing.T) {
			s := newListScratch(t)
			src := filepath.Join(s.x, "one.txt")
			writeFile(t, src)
			moveTo(t, s.x, "one.txt")
			id := listIDFor(t, s.x, "one.txt")
			if code, out, diag := runFrom(t, s.x, tc.args(id)...); code != exitOK {
				t.Fatalf("settling the record: exit=%d, stdout=%q, stderr=%q", code, out, diag)
			}
			want := []string{stateStaged, stateTrashed, tc.state}
			history := journalRecords(t, s.uidDir)
			if len(history) != len(want) {
				t.Fatalf("fixture history has %d records, want %d", len(history), len(want))
			}
			for i, rec := range history {
				if string(rec.ID) != id || rec.State != want[i] {
					t.Fatalf("fixture history[%d] = %q/%q; want %q/%q", i, rec.ID, rec.State, id, want[i])
				}
			}

			for range 2 {
				if code, out, diag := runFrom(t, s.x, "--fsck", "--compact"); code != exitOK {
					t.Fatalf("compact: exit=%d, stdout=%q, stderr=%q", code, out, diag)
				}
				if raw, err := os.ReadFile(journalPath(s)); err != nil || len(raw) != 0 {
					t.Fatalf("settled history survived compaction: %q, %v", raw, err)
				}
			}
			if code, out, diag := runFrom(t, s.x, "--fsck"); code != exitOK || out != "" || diag != "" {
				t.Errorf("settled history reappeared: exit=%d, stdout=%q, stderr=%q", code, out, diag)
			}
		})
	}
}

func TestAC22CompactKeepsReusedIDWithLiveRecord(t *testing.T) {
	s := newListScratch(t)
	fixedJournalClock(t, time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC))
	first := filepath.Join(s.x, "shared.txt")
	second := filepath.Join(s.y, "shared.txt")
	for path, value := range map[string]string{first: "first", second: "second"} {
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	moveTo(t, s.x, "shared.txt")
	id := listIDFor(t, s.x, "shared.txt")
	if code, out, diag := runFrom(t, s.x, "--restore="+id); code != exitOK {
		t.Fatalf("restore first: exit=%d, stdout=%q, stderr=%q", code, out, diag)
	}
	moveTo(t, s.y, "shared.txt")
	if reused := listIDFor(t, s.y, "shared.txt"); reused != id {
		t.Fatalf("fixture did not reuse ID: %q != %q", reused, id)
	}
	read := func() []byte {
		t.Helper()
		raw, err := os.ReadFile(journalPath(s))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	compact := func() {
		t.Helper()
		if code, out, diag := runFrom(t, s.y, "--fsck", "--compact"); code != exitOK {
			t.Fatalf("compact: exit=%d, stdout=%q, stderr=%q", code, out, diag)
		}
	}
	before := read()
	compact()
	after := read()
	if len(after) > len(before) {
		t.Errorf("journal grew from %d to %d bytes", len(before), len(after))
	}
	if rec := lastRecord(t, s.uidDir, id); string(rec.Src) != second || rec.State != stateTrashed {
		t.Errorf("latest record for reused ID = %+v, want live record for %s", rec, second)
	}
	compact()
	if !bytes.Equal(after, read()) {
		t.Error("the second compaction changed the journal")
	}
	if code, out, diag := runFrom(t, s.y, "--restore="+id); code != exitOK {
		t.Fatalf("restore reused ID: exit=%d, stdout=%q, stderr=%q", code, out, diag)
	}
	for path, want := range map[string]string{first: "first", second: "second"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Errorf("%s = %q, %v; want %q", path, data, err, want)
		}
	}
}
