package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The lifecycle of the value checkOperand hands back: what a refusal carries, what
// close() is allowed to close, and the operands that name nothing. These are the
// properties the move engine of 1c2 depends on, so they live apart from the checks
// themselves (NFR-9 keeps either file reviewable on its own).

// TestCheckOperandRefusalLeavesNoDescriptorIsTheRegressionForM1: every refusal after
// the containing directory was opened used to return the *zero* operandRef, whose
// dirFD is 0 — and 0 is stdin. The engine of 1c2 writes `ref, err := checkOperand(...)`
// followed by `defer ref.close()`, so one refused operand would have taken stdin away
// from the FR-13 prompts and left the kernel free to reuse the descriptor.
func TestCheckOperandRefusalLeavesNoDescriptor(t *testing.T) {
	if _, err := lstatPath("/proc"); err != nil {
		t.Skip("no /proc")
	}
	root := t.TempDir()
	basket := filepath.Join(root, trashDirName, "1000")
	if err := os.MkdirAll(basket, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(basket, "f")
	if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Each case names the check that must refuse it, and the reason is part of the
	// expectation: without it a case can pass on a *different* refusal and prove
	// nothing about the branch it is labelled with. That is how the first version of
	// this test managed to call "/proc/self" an FR-22 case while the answer came from
	// FR-21 — the synthetic table in that test renamed the device under everything.
	cases := []struct {
		name       string
		arg        string
		wantReason string
	}{
		{"FR-5", root + "/.", "refusing to remove"},
		{"FR-22", "/proc/self", "pseudo filesystem 'proc' is not supported"},
		{"FR-23", "/", "filesystem root"},
		{"FR-24", victim, "already in a trash directory"},
		{"ENOENT", filepath.Join(root, "absent"), "No such file or directory"},
	}
	for _, c := range cases {
		ref, err := checkOperand(c.arg, newView(t), checkPolicy{})
		if err == nil {
			t.Errorf("%s: the operand was accepted, the case proves nothing", c.name)
			ref.close()
			continue
		}
		if !strings.Contains(err.Error(), c.wantReason) {
			t.Errorf("%s: refused for the wrong reason: %s (want %q)", c.name, err, c.wantReason)
		}
		if ref.dirFD >= 0 {
			t.Errorf("%s: refused operand carries dirFD = %d", c.name, ref.dirFD)
		}
		ref.close()
	}
}

// TestCheckOperandMountedSubtreeRefusalLeavesNoDescriptor keeps FR-29 in the same
// property, in its own test: it is the one refusal that needs a synthetic table, and
// that table redefines the device under every other operand.
func TestCheckOperandMountedSubtreeRefusalLeavesNoDescriptor(t *testing.T) {
	root := t.TempDir()
	mounted := filepath.Join(root, "t")
	if err := os.Mkdir(mounted, 0o700); err != nil {
		t.Fatal(err)
	}
	writeMountTable(t, fmt.Sprintf("1 0 %s / / rw,relatime - ext4 /dev/sda1 rw\n2 1 8:2 / %s/m rw,relatime - xfs /dev/sdb1 rw\n",
		devString(mustRootDev(t, root)), mounted))

	ref, err := checkOperand(mounted, newView(t), checkPolicy{})
	if err == nil {
		ref.close()
		t.Fatal("a subtree with a mount inside was accepted")
	}
	if !strings.Contains(err.Error(), "contains mounted directory") {
		t.Errorf("refused for the wrong reason: %s", err)
	}
	if ref.dirFD >= 0 {
		t.Errorf("refused operand carries dirFD = %d", ref.dirFD)
	}
	ref.close()
}

// TestCheckOperandRefusesAMountWithNonASCIIWhitespace is FR-29 on a table the parser
// must not lose. U+00A0 in a mount point is not escaped by the kernel, and a parser that
// splits the line on Unicode whitespace rejects the line — and with it the whole table,
// which turns the nested-mount check off for every operand instead of only this one.
func TestCheckOperandRefusesAMountWithNonASCIIWhitespace(t *testing.T) {
	root := t.TempDir()
	operand := filepath.Join(root, "t")
	if err := os.Mkdir(operand, 0o700); err != nil {
		t.Fatal(err)
	}
	mountPoint := operand + "/m\u00a0nt"
	writeMountTable(t, fmt.Sprintf("1 0 %s / / rw,relatime - ext4 /dev/sda1 rw\n2 1 8:2 / %s rw,relatime - xfs /dev/sdb1 rw\n",
		devString(mustRootDev(t, root)), mountPoint))

	ref, err := checkOperand(operand, newView(t), checkPolicy{})
	if err == nil {
		ref.close()
		t.Fatal("a subtree with a non-ASCII mount point inside was accepted")
	}
	if !strings.Contains(err.Error(), "contains mounted directory") {
		t.Errorf("refused for the wrong reason: %s", err)
	}
	if ref.dirFD >= 0 {
		t.Errorf("refused operand carries dirFD = %d", ref.dirFD)
	}
	ref.close()
}

// TestCheckOperandCloseDoesNotTakeStdin runs the failure the review found: closing the
// value that came back with a refusal must leave stdin open.
func TestCheckOperandCloseDoesNotTakeStdin(t *testing.T) {
	// No skip here: a suite in which fd 0 is already closed is a suite where this
	// bug has already happened, and skipping is exactly the silence that hid it once.
	if _, err := fstatFD(0); err != nil {
		t.Fatalf("stdin was already closed when this test started: %v", err)
	}
	root := t.TempDir()
	// The basket has to exist: refusing it *because it is a basket* is the path that
	// runs after the directory was opened, which is the only place a refusal has a
	// descriptor to lose. A missing `.trash` is refused earlier, by the lstat.
	if err := os.Mkdir(filepath.Join(root, trashDirName), 0o1777); err != nil {
		t.Fatal(err)
	}
	ref, err := checkOperand(filepath.Join(root, trashDirName), newView(t), checkPolicy{})
	if err == nil {
		ref.close()
		t.Fatal("the basket itself should be refused")
	}
	// The pattern the engine of 1c2 uses: take the value, defer the close, and let
	// the prompts of FR-13 read stdin afterwards.
	ref.close()
	if _, err := fstatFD(0); err != nil {
		t.Fatalf("stdin was closed while handling a refused operand: %v", err)
	}
}

// TestCheckOperandEmptyOperandIsNotTheWorkingDirectory is the regression for M-2: ""
// names nothing, and answering it with the process working directory makes every check
// below describe the wrong object — from "/" it reported "filesystem root", from a
// temporary directory it reported *success*.
func TestCheckOperandEmptyOperandIsNotTheWorkingDirectory(t *testing.T) {
	for _, cwd := range []string{"/", t.TempDir()} {
		t.Chdir(cwd)
		ref, err := checkOperand("", newView(t), checkPolicy{})
		if err == nil {
			t.Fatalf("%s: the empty operand was accepted (%+v)", cwd, ref)
		}
		if ref.dirFD >= 0 {
			t.Errorf("%s: dirFD = %d, want no descriptor", cwd, ref.dirFD)
		}
		var oe *operandError
		if !errors.As(err, &oe) || !oe.missing || !oe.hiddenByForce() {
			t.Errorf("%s: error = %v, want a missing-operand error that -f can hide", cwd, err)
		}
		if !errors.Is(err, syscall.ENOENT) {
			t.Errorf("%s: error = %v, want ENOENT", cwd, err)
		}
		if got, want := err.Error(), "cannot move '': No such file or directory"; got != want {
			t.Errorf("%s: error = %s, want %s", cwd, got, want)
		}
	}
}

// TestCheckOperandMissingFlagCoversEveryWayToBeMissing pins the flag -f will be
// decided on in 1c2: a missing component, a *file* where a directory was expected
// (which fails on the parent open, not on the lstat), and a plain missing object.
func TestCheckOperandMissingFlagCoversEveryWayToBeMissing(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []string{
		filepath.Join(dir, "absent"),      // ENOENT from the lstat
		filepath.Join(dir, "absent", "x"), // ENOTDIR from opening the parent
		plain + "/x",                      // ENOTDIR: a file cannot contain anything
	}
	for _, arg := range cases {
		_, err := checkOperand(arg, newView(t), checkPolicy{})
		var oe *operandError
		if !errors.As(err, &oe) {
			t.Errorf("%s: error = %v, want an operand error", arg, err)
			continue
		}
		if !oe.missing {
			t.Errorf("%s: missing = false (errno %v), but rm's -f hides this operand", arg, oe.errno)
		}
		if !oe.hiddenByForce() {
			t.Errorf("%s: hiddenByForce = false, want -f to hide it (FR-8)", arg)
		}
	}
}

// TestCheckOperandRefusesBothBasketNames closes the gap the review found in FR-24:
// with the basket renamed, `.trash` is still refused. The specification says an operand
// `.trash` is refused always, and the effective name is the one the program would
// itself use — both, not one of them.
func TestCheckOperandRefusesBothBasketNames(t *testing.T) {
	root := t.TempDir()
	t.Setenv(trashDirNameVar, "waste")
	for _, name := range []string{"waste", trashDirName} {
		f := filepath.Join(root, name, "1000", "f")
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := checkOperand(f, newView(t), checkPolicy{})
		if err == nil || !strings.Contains(err.Error(), "already in a trash directory") {
			t.Errorf("%s: error = %v, want the FR-24 refusal", name, err)
		}
	}
	// A name that merely starts like one is not a basket.
	other := filepath.Join(root, ".trashcan", "f")
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref, err := checkOperand(other, newView(t), checkPolicy{})
	if err != nil {
		t.Errorf(".trashcan: error = %v, want the operand accepted", err)
		return
	}
	ref.close()
}

func mustRootDev(t *testing.T, path string) uint64 {
	t.Helper()
	root, err := fsRootOf(path)
	if err != nil {
		t.Fatal(err)
	}
	return root.dev
}
