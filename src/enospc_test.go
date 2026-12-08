package main

// AC-24, the ENOSPC half: a full filesystem must not lose the object. The static guard says
// where deletion is allowed; this test says what the *user* sees when the filesystem refuses
// to take the journal record - the documented answer is a refusal with the kernel's own
// wording ("cannot write trash index: no space left on device") and the object still where
// it was, after which the same move works once there is room again.
//
// The filesystem is a real tmpfs with a size limit, mounted in a private namespace (the
// fixture of init_test.go): the object has to be on the same filesystem as the basket, so a
// full filesystem cannot be faked from outside it.

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// fillFilesystem writes to path until the kernel answers ENOSPC, and returns how that
// happened. Anything else is a failure of the fixture, not a small filesystem.
func fillFilesystem(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	chunk := make([]byte, 64<<10)
	for i := 0; ; i++ {
		if _, err := f.Write(chunk); err != nil {
			if errors.Is(err, syscall.ENOSPC) {
				return
			}
			t.Fatalf("write to %s after %d chunks = %v, want ENOSPC", path, i, err)
		}
	}
}

func TestAFullFilesystemRefusesTheMoveAndKeepsTheObject(t *testing.T) {
	runAsMappedRoot(t, func(t *testing.T) {
		base := os.Getenv(rootNSTestDirEnv)
		if base == "" {
			t.Fatalf("%s is not set", rootNSTestDirEnv)
		}
		if os.Getuid() != 0 {
			t.Fatalf("the child must run as the mapped root, got uid %d", os.Getuid())
		}
		// Small on purpose: filling it has to take a moment, not a minute.
		mnt := mountTmpfs(t, base, "full", "size=1M")
		data := filepath.Join(mnt, "data")
		if err := os.Mkdir(data, 0o700); err != nil {
			t.Fatal(err)
		}
		// The basket and the journal exist before the filesystem is filled, so that the
		// failing call below is the record append and nothing else.
		uidDir := prepareBasketWithAFullJournal(t, mnt)

		second := filepath.Join(data, "second")
		if err := os.WriteFile(second, []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		filler := filepath.Join(mnt, "filler")
		fillFilesystem(t, filler)

		code, out, errOut := runOnce(t, second)
		if code != exitFailure {
			t.Fatalf("the move on a full filesystem exit = %d, want %d (stdout %q, stderr %q)",
				code, exitFailure, out, errOut)
		}
		if !strings.Contains(errOut, "cannot write trash index: no space left on device") {
			t.Errorf("stderr = %q, want the refusal to name the index and the kernel's reason", errOut)
		}
		// AC-24: the object is where it was, and nothing of it is in the basket.
		body, err := os.ReadFile(second)
		if err != nil || string(body) != "payload" {
			t.Errorf("the operand = %q, %v, want it untouched at %s", body, err, second)
		}
		if names := movedNames(t, uidDir); len(names) != 0 {
			t.Errorf("basket holds %v, want nothing: the object stayed where it was", names)
		}

		// -f hides "nothing here", not a filesystem that refused the record (FR-8): the same
		// refusal comes again, word for word.
		code, _, errOut = runOnce(t, "-f", second)
		if code != exitFailure || !strings.Contains(errOut, "no space left on device") {
			t.Errorf("-f run exit = %d, stderr %q, want the same refusal", code, errOut)
		}
		if _, err := lstatPath(second); err != nil {
			t.Errorf("-f run moved the object: %v", err)
		}

		// A full filesystem is a state, not a loss: the same move works once there is room,
		// which is what makes the refusal above a delay rather than a failure.
		if err := os.Remove(filler); err != nil {
			t.Fatal(err)
		}
		code, out, errOut = runOnce(t, second)
		if code != exitOK {
			t.Fatalf("the move after making room exit = %d, want %d (stdout %q, stderr %q)",
				code, exitOK, out, errOut)
		}
		if names := movedNames(t, uidDir); len(names) != 1 || !strings.HasSuffix(names[0], "-second") {
			t.Errorf("basket holds %v, want the object moved there", names)
		}
	})
}

// prepareBasketWithAFullJournal builds `<trash>/<uid>` the way FR-25 names it and writes a
// journal whose last page is exactly used up, then returns the per-user directory.
//
// The last page matters: tmpfs allocates a page at a time, so a journal with room left in its
// last page accepts one more record on a full filesystem - which is what the first version of
// this test measured, and it measured the wrong thing. With the page full, any append needs a
// new one, and a full filesystem cannot give it.
func prepareBasketWithAFullJournal(t *testing.T, root string) string {
	t.Helper()
	uidDir := filepath.Join(root, trashDirName, strconv.Itoa(os.Getuid()))
	for _, mk := range []struct {
		path string
		mode uint32
	}{
		{filepath.Join(root, trashDirName), trashRootMode},
		{uidDir, perUserMode},
	} {
		if err := os.Mkdir(mk.path, 0o700); err != nil {
			t.Fatal(err)
		}
		// syscall.Chmod, not os.Chmod: the sticky bit is ModeSticky in a FileMode and
		// S_ISVTX in a mode, and only one of the two is what FR-25 promises (init_test.go
		// makes the same point).
		if err := syscall.Chmod(mk.path, mk.mode); err != nil {
			t.Fatal(err)
		}
	}
	// A line that is valid JSONL and carries an unknown field, which the readers ignore
	// (FR-40): the padding is the only way to fill the page without inventing a record the
	// reader would have to accept. The record names an object nobody moved (state missing),
	// so a reader that visits it says nothing about this fixture being dirty.
	pageSize := os.Getpagesize()
	line := `{"v":1,"id":"pad","src":"/pad","state":"missing","pad":"`
	tail := `"}` + "\n"
	pad := pageSize - len(line) - len(tail)
	if pad < 0 {
		t.Fatalf("the padding template is longer than a page: %d", pageSize)
	}
	body := line + strings.Repeat("x", pad) + tail
	if len(body) != pageSize {
		t.Fatalf("journal line is %d bytes, want %d", len(body), pageSize)
	}
	journal := filepath.Join(uidDir, indexName)
	if err := os.WriteFile(journal, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := lstatPath(journal); err != nil || st.Size%int64(pageSize) != 0 {
		t.Fatalf("journal size %d/%v, want a whole number of pages", st.Size, err)
	}
	return uidDir
}
