package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The write-protected half of FR-13: which object the kernel calls unwritable, which
// errnos count, and what that does to the question. Split out of prompt_test.go by
// NFR-9; the decisions that combine mode, tty and mode-of-operation stay there.

func TestWriteProtectedIsAboutWriting(t *testing.T) {
	// The object half of FR-13, measured on the filesystem rather than on mode bits
	// read from a table: what counts is the answer of faccessat(AT_EACCESS, W_OK), and
	// only EACCES counts as write-protected.
	if canWriteAnyFile() {
		t.Skip("running as root: nothing is write-protected (FR-13)")
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name  string
		mkdir bool
		mode  uint32
		want  bool
	}{
		{"writable-file", false, 0o644, false},
		{"read-only-file", false, 0o444, true},
		{"no-bits-file", false, 0o000, true},
		{"writable-dir", true, 0o755, false},
		{"read-only-dir", true, 0o555, true},
		// Writable but not readable: W_OK says writable, and that is the answer
		// FR-13 wants even though the contents cannot be listed.
		{"write-only-dir", true, 0o300, false},
	} {
		path := filepath.Join(dir, tc.name)
		var err error
		if tc.mkdir {
			err = os.Mkdir(path, 0o700)
		} else {
			err = os.WriteFile(path, []byte("x"), 0o600)
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := syscall.Chmod(path, tc.mode); err != nil {
			t.Fatalf("%s: chmod: %v", tc.name, err)
		}

		ref, err := checkOperand(path, newFSView(), checkPolicy{})
		if err != nil {
			t.Fatalf("%s: checkOperand: %v", tc.name, err)
		}
		got := writeProtected(&ref)
		ref.close()
		if got != tc.want {
			t.Errorf("%s (mode %04o): writeProtected = %v, want %v", tc.name, tc.mode, got, tc.want)
		}
	}
}

func TestSymlinkIsNeverWriteProtected(t *testing.T) {
	// FR-13: the link is what moves, and W_OK on its name would report the target's
	// permissions. The target has to be write-protected for this test to say anything,
	// so both halves are checked.
	if canWriteAnyFile() {
		t.Skip("running as root: nothing is write-protected (FR-13)")
	}
	dir := t.TempDir()
	target := readOnlyFile(t, dir, "target", "x")
	link := filepath.Join(dir, "link")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}

	targetRef, err := checkOperand(target, newFSView(), checkPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	defer targetRef.close()
	if !writeProtected(&targetRef) {
		t.Fatal("the target of the link is not write-protected: the case proves nothing")
	}

	linkRef, err := checkOperand(link, newFSView(), checkPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	defer linkRef.close()
	if writeProtected(&linkRef) {
		t.Errorf("a symbolic link to %s counted as write-protected (FR-13)", quoteName(target))
	}
}

func TestRootIsNotAskedAboutWriteProtectedObjects(t *testing.T) {
	// FR-13 exempts root from the write-protected question only. The exemption is a
	// property of who runs the program, so the assertion is the rule for whoever is
	// standing here: root must see no question about an object nobody else could write,
	// and a non-root user must see one.
	dir := t.TempDir()
	protected := readOnlyFile(t, dir, "p", "x")
	o := newOptions() // interactiveDefault, the mode where the exemption applies

	asked, _, _, err := askOf(o, protected, true, "y\n")
	if err != nil {
		t.Fatal(err)
	}
	if asked == canWriteAnyFile() {
		t.Errorf("euid %d: asked=%v, want %v (FR-13)", os.Geteuid(), asked, !canWriteAnyFile())
	}
	if canWriteAnyFile() {
		return
	}

	// The second half of the exemption: -i still asks root everything it asks anybody
	// else, because that question is not about permissions.
	always := newOptions()
	always.interactive = interactiveAlways
	asked, _, _, err = askOf(always, protected, true, "y\n")
	if err != nil {
		t.Fatal(err)
	}
	if !asked {
		t.Error("-i did not ask about a write-protected object")
	}
}

func TestAlwaysModeStillNamesTheWriteProtectedObject(t *testing.T) {
	// -i asks about everything, and the wording of the question keeps the
	// write-protected half of the answer: rm prints "remove write-protected regular
	// file 'f'? " for `-rm -i f` on a mode 0444 file, and the wording is what AC-3
	// compares byte for byte. Measured against rm 9.11 on 2026-11-28; the first version
	// of this substage passed false here and printed the shorter text.
	if canWriteAnyFile() {
		t.Skip("running as root: nothing is write-protected (FR-13)")
	}
	dir := t.TempDir()
	protected := readOnlyFile(t, dir, "p", "x")
	writable := filepath.Join(dir, "w")
	if err := os.WriteFile(writable, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	o := newOptions()
	o.interactive = interactiveAlways
	for _, tc := range []struct {
		path string
		tty  bool
		want string
	}{
		{protected, false, "trash: remove write-protected regular file " + quoteName(protected) + "? "},
		{protected, true, "trash: remove write-protected regular file " + quoteName(protected) + "? "},
		{writable, false, "trash: remove regular file " + quoteName(writable) + "? "},
		{writable, true, "trash: remove regular file " + quoteName(writable) + "? "},
	} {
		asked, _, stderr, err := askOf(o, tc.path, tc.tty, "y\n")
		if err != nil {
			t.Fatalf("%s tty=%v: %v", tc.path, tc.tty, err)
		}
		if !asked {
			t.Errorf("%s tty=%v: no question was printed", tc.path, tc.tty)
		}
		if stderr != tc.want {
			t.Errorf("%s tty=%v: question = %q, want %q", tc.path, tc.tty, stderr, tc.want)
		}
	}
}

// TestOnlyEACCESCountsAsWriteProtected pins the errno half of FR-13. A file on a
// read-only filesystem, the one situation where a errno other than EACCES turns up in
// practice, needs root to produce, so the rule is pinned where it lives instead of
// through a file the test cannot make.
func TestOnlyEACCESCountsAsWriteProtected(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
		why  string
	}{
		{syscall.EACCES, true, "FR-13 names this errno and nothing else"},
		{fmt.Errorf("faccessat: %w", syscall.EACCES), true, "the same errno behind a wrapper"},
		{nil, false, "the object is writable: no question"},
		{syscall.EROFS, false, "a read-only filesystem is not a permission to ask about"},
		{syscall.ENOENT, false, "a vanished object is the move's failure, not a question"},
		{syscall.EIO, false, "an unreadable answer must not become a prompt"},
	} {
		if got := countsAsWriteProtected(tc.err); got != tc.want {
			t.Errorf("countsAsWriteProtected(%v) = %v, want %v: %s", tc.err, got, tc.want, tc.why)
		}
	}
}
