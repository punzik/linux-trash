package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The parts of substage 1c1 that are pure functions: the FR-8 table, the operand
// splitting that decides which component the engine renames, and the helpers the check
// cases share. They live here so that checks_test.go, which is about the checks and
// their order, stays inside the NFR-9 line limit.

func TestForceHidesOnlyWhatRmHides(t *testing.T) {
	// FR-8, transcribed from remove.c: the list is closed, and EROFS is in it only
	// for an object that is not there. The last two rows are the FR-8 rule of rev.16:
	// the same errno as an answer of the operation, not of the question about the
	// object, is not in the list (X-13).
	cases := []struct {
		errno   syscall.Errno
		missing bool
		refused bool
		want    bool
	}{
		{syscall.ENOENT, true, false, true},
		{syscall.ENOTDIR, true, false, true},
		{syscall.EILSEQ, false, false, true},
		{syscall.EINVAL, false, false, true},
		{syscall.EROFS, true, false, true},
		{syscall.EROFS, false, false, false},
		{syscall.EACCES, false, false, false},
		{syscall.EISDIR, false, false, false},
		{syscall.EPERM, false, false, false},
		{syscall.EXDEV, false, false, false},
		{syscall.EINVAL, false, true, false},
		{syscall.EOPNOTSUPP, false, true, false},
		{0, false, false, false},
	}
	for _, c := range cases {
		e := &operandError{arg: "x", errno: c.errno, missing: c.missing, moveRefused: c.refused}
		if got := e.hiddenByForce(); got != c.want {
			t.Errorf("errno %v missing=%v refused=%v: hiddenByForce = %v, want %v",
				c.errno, c.missing, c.refused, got, c.want)
		}
	}
}

func TestSplitOperandAndLastComponent(t *testing.T) {
	cases := []struct {
		arg       string
		dir, name string
		last      string
	}{
		{"f", ".", "f", "f"},
		{"f/", ".", "f", "f"},
		{"a/b", "a", "b", "b"},
		{"a/b/", "a", "b", "b"},
		{"/x", "/", "x", "x"},
		{"/", "/", "", ""},
		{"a/.", "a", ".", "."},
		{"a/..", "a", "..", ".."},
		{"", ".", "", ""},
	}
	for _, c := range cases {
		dir, name := splitOperand(c.arg)
		if dir != c.dir || name != c.name {
			t.Errorf("splitOperand(%q) = %q, %q, want %q, %q", c.arg, dir, name, c.dir, c.name)
		}
		if got := lastComponent(c.arg); got != c.last {
			t.Errorf("lastComponent(%q) = %q, want %q", c.arg, got, c.last)
		}
	}
}

// TestCheckOperandNamesTheOperandAsGiven pins FR-6: the message quotes what the user
// typed and never the resolved path, so a name that needs FR-10 quoting is quoted and a
// trailing slash that the engine dropped still shows up.
func TestCheckOperandNamesTheOperandAsGiven(t *testing.T) {
	dir := t.TempDir()
	arg := filepath.Join(dir, "two words") + "/"
	_, err := checkOperand(arg, newView(t), checkPolicy{})
	want := "cannot move " + quoteName(arg) + ": No such file or directory"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

// TestCheckOperandDoesNotWrite is the 1c1 promise: the checks read, and nothing else.
// A basket must not appear next to an operand that was merely inspected, and the
// operand must still be there afterwards.
func TestCheckOperandDoesNotWrite(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readDirNames(t, root)

	for _, arg := range []string{f, filepath.Join(root, "absent"), root + "/."} {
		ref, err := checkOperand(arg, newView(t), checkPolicy{})
		if err == nil {
			ref.close()
		}
	}
	if after := readDirNames(t, root); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("the checks changed the directory: before %v, after %v", before, after)
	}
}

func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// devString is the inverse of parseDev: it puts an st_dev back into the "major:minor"
// form the mount table writes. A synthetic table has to name the device the operand is
// really on, or the test would be exercising FR-21 instead of the check it sets up.
func devString(dev uint64) string {
	major := (dev >> 8) & 0xfff
	minor := (dev & 0xff) | ((dev >> 12) & ^uint64(0xff))
	return fmt.Sprintf("%d:%d", major, minor)
}

// TestCheckOperandRefusesOperandsInTheRenamedBasket is the other half of FR-24: the
// component that marks a basket is the one in effect, not the default spelling. Under
// TRASH_DIRNAME the basket is <root>/<name>, and an operand inside it is still inside a
// trash directory.
func TestCheckOperandRefusesOperandsInTheRenamedBasket(t *testing.T) {
	root := t.TempDir()
	t.Setenv(trashDirNameVar, "waste")
	basket := filepath.Join(root, "waste", "1000")
	if err := os.MkdirAll(basket, 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(basket, "251127094112-f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := checkOperand(f, newView(t), checkPolicy{})
	if err == nil || !strings.Contains(err.Error(), "already in a trash directory") {
		t.Fatalf("error = %v, want the FR-24 refusal for a renamed basket", err)
	}
	// The same run must not refuse an ordinary operand next to it.
	keep := filepath.Join(root, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref, err := checkOperand(keep, newView(t), checkPolicy{})
	if err != nil {
		t.Fatalf("an operand outside the basket was refused: %v", err)
	}
	ref.close()
}
