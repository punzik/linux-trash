package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestMoveCarriesAHardLinkWithoutADistinction is FR-34 and the second half of AC-16.
//
// A rename moves one name, not the object, so the other path to the same inode stays where
// it was. The specification asks for no warning about that (D-17), which is the part a test
// has to say out loud: a program that decided to be helpful here would fail this test by
// printing something.
func TestMoveCarriesAHardLinkWithoutADistinction(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	if err := os.WriteFile(first, []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, second); err != nil {
		t.Fatal(err)
	}
	if st, err := lstatPath(first); err != nil || st.Nlink != 2 {
		t.Fatalf("the fixture does not have two names for one inode: nlink=%v, %v",
			st.Nlink, err)
	}

	e := newTestEngine(t, nil)
	if _, err := e.s.moveOperand(first); err != nil {
		t.Fatalf("moveOperand: %v", err)
	}

	// The other name is untouched: same inode, same content, still where it was.
	st, err := lstatPath(second)
	if err != nil {
		t.Fatalf("the second path is gone: %v", err)
	}
	if data, err := os.ReadFile(second); err != nil || string(data) != "shared" {
		t.Errorf("the second path holds %q, %v, want %q", data, err, "shared")
	}
	if _, err := lstatPath(first); err != syscall.ENOENT {
		t.Errorf("the named operand is still there: %v", err)
	}

	// The object in the basket and the surviving path are one object: one inode, still
	// two names, because the rename only moved the name it was given.
	moved := filepath.Join(e.dirs.uidPath, "261128112233-first")
	movedSt, err := lstatPath(moved)
	if err != nil {
		t.Fatal(err)
	}
	if movedSt.Ino != st.Ino || movedSt.Dev != st.Dev {
		t.Errorf("the basket holds ino %d on dev %d, the surviving path is ino %d on dev %d: want one object", movedSt.Ino, movedSt.Dev, st.Ino, st.Dev)
	}
	if st.Nlink != 2 {
		t.Errorf("the object has %d links after the move, want 2: the other path was taken with it", st.Nlink)
	}

	// FR-34: no warning. Nothing about a hard link is said to the user.
	if e.errOut.Len() != 0 {
		t.Errorf("a hard link produced diagnostics, want none: %q", e.errOut.String())
	}
	records := e.journalRecords(t)
	if len(records) != 2 || records[0].Nlink != 2 {
		t.Errorf("records = %v, want a pair with nlink 2", records)
	}
}
