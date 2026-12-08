package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type sourceChangeAnswer func()

func (answer sourceChangeAnswer) Read(p []byte) (int, error) {
	answer()
	return copy(p, "y\n"), nil
}

func TestMoveRefusesSourceReplacedDuringPrompt(t *testing.T) {
	s := newListScratch(t)
	src := filepath.Join(s.x, "file")
	original := filepath.Join(s.x, "original")
	writeFile(t, src)
	var out, diag bytes.Buffer
	answer := sourceChangeAnswer(func() {
		if !strings.Contains(diag.String(), "remove regular file "+quoteName(src)+"? ") {
			t.Errorf("the source was replaced before the question, stderr = %q", diag.String())
		}
		if err := os.Rename(src, original); err != nil {
			t.Fatal(err)
		}
		// The replacement points to the original. Following the link would
		// report the right inode but authorize moving the wrong object.
		if err := os.Symlink(original, src); err != nil {
			t.Fatal(err)
		}
	})
	state := newRunState(interactiveOptions(), answer, &out, &diag)
	defer state.close()
	if code := state.runOperands([]string{src}); code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(diag.String(), "cannot move "+quoteName(src)+": source was replaced") || out.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q", out.String(), diag.String())
	}
	if target, err := os.Readlink(src); err != nil || target != original {
		t.Errorf("source link = %q, %v; want %q", target, err, original)
	}
	if _, err := os.Lstat(s.uidDir); !os.IsNotExist(err) {
		t.Errorf("refusal created a basket: stat = %v", err)
	}
}

func TestMoveRefusesSourceReplacedBeforeRename(t *testing.T) {
	e := newTestEngine(t, nil)
	src := filepath.Join(e.scratch, "file")
	writeFile(t, src)
	ref, err := checkOperand(src, e.s.view, e.s.pol)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.close()
	if err := ref.checkSource(); err != nil {
		t.Fatal(err)
	}
	b, err := e.s.basketFor(ref.root.root)
	if err != nil {
		t.Fatal(err)
	}
	// Change the source after the early check, before the journalled phase.
	if err := os.Rename(src, filepath.Join(e.scratch, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.moveToBasket(&ref, b); err == nil || !strings.Contains(err.Error(), "source was replaced") {
		t.Errorf("moveToBasket error = %v", err)
	}
	if data, err := os.ReadFile(src); err != nil || string(data) != "replacement" {
		t.Errorf("replacement at source = %q, %v", data, err)
	}
	records := e.journalRecords(t)
	if len(records) != 2 || records[0].State != stateStaged || records[1].State != stateError ||
		records[1].Err != "source was replaced after it was checked" {
		t.Errorf("journal = %+v; want staged and the bare reason of a replacement", records)
	}
}

// A source that disappeared instead of being replaced is "nothing to move": the
// recheck answers ENOENT, which FR-8 hides under -f and reports otherwise.
func TestVanishedSourceIsHiddenOnlyByForce(t *testing.T) {
	e := newTestEngine(t, nil)
	src := filepath.Join(e.scratch, "gone")
	writeFile(t, src)
	ref, err := checkOperand(src, e.s.view, e.s.pol)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.close()
	b, err := e.s.basketFor(ref.root.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	_, moveErr := e.s.moveToBasket(&ref, b)
	if !errors.Is(moveErr, syscall.ENOENT) {
		t.Fatalf("moveToBasket error = %v, want ENOENT", moveErr)
	}
	if hidden, _ := hiddenByForce(moveErr, newOptions()); hidden {
		t.Error("a vanished source was hidden without -f")
	}
	force := newOptions()
	force.ignoreMissingFiles = true
	if hidden, _ := hiddenByForce(moveErr, force); !hidden {
		t.Error("a vanished source was reported under -f")
	}
}
