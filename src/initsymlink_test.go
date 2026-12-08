package main

// Which filesystem --init prepares (FR-57, FR-20, FR-41). The basket a move will use is the
// basket of the filesystem the object is on, and a move reaches that place through the
// descriptor it opens. Two spellings therefore have two answers:
//
//   - a symbolic link *in the directory* of the path leads to the filesystem the object will
//     land on, because the move resolves the parent through the kernel;
//   - a symbolic link that *is* the operand is moved as a link (FR-33), so the filesystem it
//     belongs to is its parent's, and --init has to prepare that one.
//
// --init used to clean the text, which answered the first spelling with the filesystem the
// link sits on. The two filesystems are real tmpfs mounts in a private namespace (the fixture
// of init_test.go): the question is which mount table entry covers the path, so a synthetic
// table would answer for whatever this test wrote into it.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInitPreparesTheFilesystemOfTheObject(t *testing.T) {
	runAsMappedRoot(t, func(t *testing.T) {
		base := os.Getenv(rootNSTestDirEnv)
		if base == "" {
			t.Fatalf("%s is not set", rootNSTestDirEnv)
		}
		if os.Getuid() != 0 {
			t.Fatalf("the child must run as the mapped root, got uid %d", os.Getuid())
		}

		// fixture pairs the two filesystems the answer has to tell apart. Each case gets its
		// own pair: a basket created by one case would answer for the next.
		pair := func(t *testing.T, name string) (here, there, link string) {
			t.Helper()
			here = mountTmpfs(t, base, name+"-here")
			there = mountTmpfs(t, base, name+"-there")
			link = filepath.Join(here, "link")
			if err := os.Symlink(there, link); err != nil {
				t.Fatal(err)
			}
			return here, there, link
		}
		wantCreated := func(root string) string {
			return "created " + quoteName(filepath.Join(root, trashDirName)) + "\n" +
				"created " + quoteName(filepath.Join(root, trashDirName, "0")) + "\n"
		}

		t.Run("a link in the directory", func(t *testing.T) {
			here, there, link := pair(t, "in-dir")
			if err := os.Mkdir(filepath.Join(there, "data"), 0o700); err != nil {
				t.Fatal(err)
			}
			// The path exists, and every component of it except the link itself is on `there`.
			code, out, errOut := runOnce(t, "--init", "-v", filepath.Join(link, "data"))
			if code != exitOK {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, exitOK, errOut)
			}
			if want := wantCreated(there); out != want {
				t.Errorf("stdout = %q, want %q: the basket belongs to the filesystem the link leads to", out, want)
			}
			if _, err := lstatPath(filepath.Join(here, trashDirName)); !os.IsNotExist(err) {
				t.Errorf("%s/.trash exists (lstat: %v): --init prepared the filesystem the link sits on",
					here, err)
			}

			// One step further, where nothing exists yet: the existing part is resolved
			// through the kernel and the rest is appended as typed, so the answer is the same
			// filesystem and the basket is the one just created.
			code, out, errOut = runOnce(t, "--init", "-v", filepath.Join(link, "not-there"))
			if code != exitOK {
				t.Fatalf("--init of a missing path beyond the link exit = %d, want %d (stderr %q)",
					code, exitOK, errOut)
			}
			if out != "" {
				t.Errorf("stdout = %q, want empty: the basket of that filesystem is already there", out)
			}
			if _, err := lstatPath(filepath.Join(here, trashDirName)); !os.IsNotExist(err) {
				t.Errorf("%s/.trash exists (lstat: %v): the missing tail was resolved textually", here, err)
			}
		})

		t.Run("a link as the operand", func(t *testing.T) {
			here, there, link := pair(t, "as-operand")
			code, out, errOut := runOnce(t, "--init", "-v", link)
			if code != exitOK {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, exitOK, errOut)
			}
			if want := wantCreated(here); out != want {
				t.Errorf("stdout = %q, want %q: the operand is moved as a link, so its filesystem is its parent's",
					out, want)
			}
			if _, err := lstatPath(filepath.Join(there, trashDirName)); !os.IsNotExist(err) {
				t.Errorf("%s/.trash exists (lstat: %v): the last component was resolved through the link",
					there, err)
			}
		})
	})
}
