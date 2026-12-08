package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A move out of a directory the user cannot read (FR-1: the one difference from rm here was
// undocumented, and it was this). Renaming a known name asks
// the kernel for search and write on the parent, not read, so `rm d/f` succeeds where d is
// mode 300; an engine that opened the parent O_RDONLY refused there with "Permission
// denied" for a reason the user could not act on. The descriptor the checks hold is an
// O_PATH one instead (openatDirSearch), and the object itself is still opened on its own,
// so every check keeps the evidence it had.
//
// The second case is the control that keeps the first honest: without write permission the
// rename must still be refused, or the change would have been "stop checking the parent".
// Its refusal comes from the rename, so - unlike a refusal of the checks - it may have left
// a basket and the staged/error pair of FR-42 behind; what the test pins is the object.

func TestMoveOutOfAParentThatCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the mode of the parent")
	}
	for _, tc := range []struct {
		name string
		mode os.FileMode
		// moved is what the kernel decides for `rm` in the same directory: 300 is
		// write+search, 100 is search only.
		moved bool
	}{
		{name: "write and search, no read", mode: 0o300, moved: true},
		{name: "search only", mode: 0o100, moved: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixedMoveClock(t)
			dir := t.TempDir()
			parent := filepath.Join(dir, "parent")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(parent, "f")
			if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(parent, tc.mode); err != nil {
				t.Fatal(err)
			}
			// The cleanup of t.TempDir has to list the parent to remove it.
			t.Cleanup(func() {
				if err := os.Chmod(parent, 0o700); err != nil {
					t.Errorf("chmod %s back: %v", parent, err)
				}
			})

			e := newTestEngine(t, nil)
			dst, err := e.s.moveOperand(src)

			if !tc.moved {
				if err == nil {
					t.Fatalf("move succeeded as %s; want a refusal: without write permission the rename cannot happen",
						dst)
				}
				if !strings.Contains(err.Error(), "Permission denied") {
					t.Errorf("error = %v, want the kernel's Permission denied", err)
				}
				if _, statErr := lstatPath(filepath.Join(parent, "f")); statErr != nil {
					t.Errorf("the operand left a directory it could not be moved out of: %v", statErr)
				}
				if names := e.basketNames(t); len(names) != 0 {
					t.Errorf("basket holds %v, want nothing", names)
				}
				return
			}

			if err != nil {
				t.Fatalf("moveOperand = %v, want the object moved out of an unreadable parent", err)
			}
			if !strings.HasSuffix(dst, "-f") {
				t.Errorf("plan = %q, want a basket name ending in -f", dst)
			}
			if _, statErr := lstatPath(src); !os.IsNotExist(statErr) {
				t.Errorf("%s is still in place (lstat: %v): nothing moved", src, statErr)
			}
			data, readErr := os.ReadFile(dst)
			if readErr != nil || string(data) != "payload" {
				t.Errorf("moved content = %q, %v, want %q", data, readErr, "payload")
			}
		})
	}
}
