package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRestoreAllDoesNotCreateAnAbsentJournal(t *testing.T) {
	s := newListScratch(t)
	dirs, err := openTrashDirs(s.root)
	if err != nil {
		t.Fatal(err)
	}
	dirs.close()

	code, out, diag := runFrom(t, s.x, "--restore", "--all")
	if code != exitOK || out != "" || !strings.Contains(diag, "holds no live entry") {
		t.Errorf("restore: exit=%d, stdout=%q, stderr=%q", code, out, diag)
	}
	if _, err := os.Lstat(filepath.Join(s.uidDir, indexName)); !os.IsNotExist(err) {
		t.Errorf("expected no journal, stat = %v", err)
	}
}

func TestRestoreAllWithReadOnlyJournal(t *testing.T) {
	for _, state := range []string{stateRestored, stateTrashed} {
		t.Run(state, func(t *testing.T) {
			s := newListScratch(t)
			src := filepath.Join(s.x, "one.txt")
			writeFile(t, src)
			moveTo(t, s.x, "one.txt")
			id := listIDFor(t, s.x, "one.txt")
			if state == stateRestored {
				if code, out, diag := runFrom(t, s.x, "--restore="+id); code != exitOK {
					t.Fatalf("setup restore: exit=%d, stdout=%q, stderr=%q", code, out, diag)
				}
			}
			path := filepath.Join(s.uidDir, indexName)
			if err := os.Chmod(path, 0o400); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err == nil {
				f.Close()
				t.Skip("current user can write a mode 0400 journal")
			}
			if !os.IsPermission(err) {
				t.Fatal(err)
			}

			code, out, diag := runFrom(t, s.x, "--restore", "--all")
			if state == stateRestored {
				if code != exitOK || out != "" || !strings.Contains(diag, "holds no live entry") {
					t.Errorf("empty restore: exit=%d, stdout=%q, stderr=%q", code, out, diag)
				}
			} else {
				if code != exitFailure || !strings.Contains(diag, "permission denied") {
					t.Errorf("restore: exit=%d, stdout=%q, stderr=%q", code, out, diag)
				}
				if _, err := os.Stat(filepath.Join(s.uidDir, id)); err != nil {
					t.Errorf("object no longer in the basket: %v", err)
				}
			}
		})
	}
}

// While restore waits for the journal lock, another writer settles the requested
// entry and reuses its ID for a file from a different source (FR-43, FR-52).
func TestRestorePathSelectsUnderJournalLock(t *testing.T) {
	for _, flag := range []string{"operand", "--path"} {
		t.Run(flag, func(t *testing.T) {
			s := newListScratch(t)
			first := filepath.Join(s.x, "shared.txt")
			second := filepath.Join(s.y, "shared.txt")
			writeFile(t, first)
			if err := os.WriteFile(second, []byte("replacement"), 0o600); err != nil {
				t.Fatal(err)
			}
			moveTo(t, s.x, "shared.txt")
			id := listIDFor(t, s.x, "shared.txt")
			rec := lastRecord(t, s.uidDir, id)
			object := filepath.Join(s.uidDir, id)

			dirs, err := openTrashDirsReadOnly(s.root)
			if err != nil {
				t.Fatal(err)
			}
			defer dirs.close()
			journal, err := openIndex(dirs.uidFD, dirs.uid)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--restore", first}
			if flag == "--path" {
				args[1] = "--path=" + first
			}
			type result struct {
				code      int
				out, diag string
			}
			done := make(chan result, 1)
			go func() {
				defer close(done)
				code, out, diag := runOnce(t, args...)
				done <- result{code, out, diag}
			}()
			defer func() {
				journal.close()
				<-done
			}()

			// Observing the second open descriptor is enough: it cannot acquire the
			// lock while ours is held. A transient read-only open before the lock
			// does not count, so a mutant that reads early cannot pass by timing.
			waitForRestoreJournalOpen(t, filepath.Join(s.uidDir, indexName), journal.fd)
			if err := os.Rename(object, first); err != nil {
				t.Fatal(err)
			}
			if err := journal.journalCommitted(rec, stateRestored); err != nil {
				t.Fatal(err)
			}
			rec.Src = byteString(second)
			if _, err := journal.journalStaged(rec); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(second, object); err != nil {
				t.Fatal(err)
			}
			if err := journal.journalCommitted(rec, stateTrashed); err != nil {
				t.Fatal(err)
			}
			journal.close()
			got := <-done
			if got.code != exitFailure || got.out != "" || !strings.Contains(got.diag, "no entry recorded from "+quoteName(first)) {
				t.Errorf("restore: exit=%d, stdout=%q, stderr=%q", got.code, got.out, got.diag)
			}
			if data, err := os.ReadFile(object); err != nil || string(data) != "replacement" {
				t.Errorf("replacement in basket = %q, %v", data, err)
			}
			if _, err := os.Lstat(second); !os.IsNotExist(err) {
				t.Errorf("replacement was moved to its source: stat = %v", err)
			}
			if latest := lastRecord(t, s.uidDir, id); latest.State != stateTrashed || string(latest.Src) != second {
				t.Errorf("replacement record changed: %+v", latest)
			}
		})
	}
}

func waitForRestoreJournalOpen(t *testing.T, path string, heldFD int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		fds, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range fds {
			fd := entry.Name()
			if fd == strconv.Itoa(heldFD) {
				continue
			}
			if target, _ := os.Readlink("/proc/self/fd/" + fd); target != path {
				continue
			}
			info, err := os.ReadFile("/proc/self/fdinfo/" + fd)
			if err != nil {
				continue
			}
			for _, line := range strings.Split(string(info), "\n") {
				if value, ok := strings.CutPrefix(line, "flags:"); ok {
					flags, err := strconv.ParseUint(strings.TrimSpace(value), 8, 64)
					if err == nil && flags&syscall.O_ACCMODE == syscall.O_RDWR {
						return
					}
				}
			}
		}
	}
	t.Fatal("restore did not open the journal for locking")
}
