package main

// AC-24's integration half, the scenario no other test reaches: the kernel itself
// answering EROFS. A chmod makes an EACCES, a full device is out of reach of a test,
// and the FR-8 table of refusal_test.go only proves the message; the row of the 4c
// inventory this file closes is the move that faces a read-only filesystem and must
// leave the object where it was, with the kernel's reason on stderr and no basket
// behind. The filesystem has to be real — a mount, not a mode bit — so the mount lives
// in a private namespace the way TestMountedSubtreeRefusalOnRealMount lives: a self-bind
// of the working directory, remounted read-only, gone with the child process.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestMoveOnAReadOnlyFilesystemKeepsTheObject is the EROFS row of the AC-24 inventory:
// every write of a move fails with the kernel's reason, the object never leaves its
// place, and the refusal creates nothing. The first write the move engine makes is the
// basket directory, so on a fully read-only filesystem the refusal lands there — the
// staged/error pair of a failed rename is the EACCES test's coverage (refusal_test.go),
// and the two compose into the same rule: whatever errno the first write meets, the
// object stays and the journal records nothing it cannot account for.
func TestMoveOnAReadOnlyFilesystemKeepsTheObject(t *testing.T) {
	if os.Getenv(erofsChildEnv) == "1" {
		runReadOnlyMoveCases(t)
		return
	}
	if os.Getenv(erofsChildEnv) != "" {
		t.Fatalf("%s is set to something this test did not set: %q", erofsChildEnv, os.Getenv(erofsChildEnv))
	}
	unshare := requireMountNamespace(t)
	base, err := os.MkdirTemp("", "trash-erofs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Logf("cleanup %s: %v", base, err)
		}
	})

	// The object is put there by an ordinary run, before the world turns read-only:
	// the move faces a filesystem that refused itself after the object arrived.
	operand := filepath.Join(base, "obj")
	if err := os.WriteFile(operand, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(unshare, "-m", "-r", os.Args[0],
		"-test.run", "^TestMoveOnAReadOnlyFilesystemKeepsTheObject$", "-test.v", "true")
	// The engine must read the namespace's own mount table, so the two redirects the
	// synthetic fixtures use do not survive into the child.
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TRASH_MOUNTINFO=") && !strings.HasPrefix(kv, "TRASH_DIRNAME=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, erofsChildEnv+"=1", mountNSTestDirEnv+"="+base)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), " FAIL:") {
		t.Errorf("the namespace child failed (%v):\n%s", err, out)
		return
	}
	if strings.Contains(string(out), " SKIP:") {
		// EROFS without a real read-only mount is not EROFS: the message tests prove
		// the text and nothing about the kernel's answer, so a child that could not
		// mount leaves the gate as a skip, never a pass.
		t.Skipf("the namespace child skipped, so no read-only mount was tested:\n%s", out)
	}
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", base); n != 0 {
		t.Errorf("%d mount entries under %s are visible outside the namespace", n, base)
	}
	// A green run leaves a trace: the suite step reports no skip, so this line is
	// what tells a reader the read-only mount really happened (review 4c, lane 1).
	t.Logf("the read-only mount under %s answered EROFS and the object kept its place", base)
}

// erofsChildEnv marks the child process; the directory it works in travels in the
// mount namespace test's own variable, because both children mount inside a namespace
// and clean up the same way.
const erofsChildEnv = "TRASH_TEST_EROFS_CHILD"

// runReadOnlyMoveCases is the body of the test inside the private namespace.
func runReadOnlyMoveCases(t *testing.T) {
	base := os.Getenv(mountNSTestDirEnv)
	if base == "" {
		t.Fatalf("%s is not set", mountNSTestDirEnv)
	}
	mountBin, err := exec.LookPath("mount")
	if err != nil {
		t.Skipf("mount is not available (%v): no read-only mount to make", err)
	}
	umountBin, err := exec.LookPath("umount")
	if err != nil {
		t.Skipf("umount is not available (%v): a mount made here could not be cleaned up", err)
	}

	// A self-bind of the working directory, remounted read-only: every path under base
	// resolves through a read-only mount, and the engine's reader — the real
	// /proc/self/mountinfo inside the namespace — names base a filesystem root, so the
	// basket would be inside the read-only filesystem too.
	if err := exec.Command(mountBin, "--bind", base, base).Run(); err != nil {
		t.Skipf("cannot bind %s in a private namespace (%v): mounting is disabled on this machine", base, err)
	}
	// Registered before the remount, so a failed remount still gives the mount back:
	// the fixtures that remove directories run after this cleanup, and a mount still
	// in place makes RemoveAll fail with EBUSY.
	t.Cleanup(func() {
		if out, err := exec.Command(umountBin, base).CombinedOutput(); err != nil {
			t.Logf("umount %s: %v (%s)", base, err, strings.TrimSpace(string(out)))
		}
	})
	if err := exec.Command(mountBin, "-o", "remount,bind,ro", base).Run(); err != nil {
		t.Skipf("cannot remount %s read-only (%v): mounting is disabled on this machine", base, err)
	}

	// The mount has to be visible to the same reader the engine uses, or the child is
	// testing nothing — and it has to be read-only, which is asked of the kernel with
	// a probe write of its own before any test runs.
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", base); n == 0 {
		t.Fatalf("the mount at %s is not in /proc/self/mountinfo: the test would prove nothing", base)
	}
	if err := os.WriteFile(filepath.Join(base, "probe"), []byte("x"), 0o600); !errors.Is(err, syscall.EROFS) {
		t.Fatalf("a write under %s answered %v, want EROFS: the mount is not read-only", base, err)
	}

	operand := filepath.Join(base, "obj")
	basket := filepath.Join(base, trashDirName)
	code, out, errOut := runOnce(t, operand)
	if code == exitOK {
		t.Fatal("the move succeeded on a read-only filesystem")
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, syscall.EROFS.Error()) {
		t.Errorf("stderr = %q, want the kernel's EROFS reason (%q) in it", errOut, syscall.EROFS.Error())
	}
	// The object never left its place, and the refusal created no basket: the first
	// write of the move is the refusal, and nothing before it writes.
	if _, err := lstatPath(operand); err != nil {
		t.Errorf("operand was touched: %v", err)
	}
	if _, err := lstatPath(basket); !os.IsNotExist(err) {
		t.Errorf("the refused move created %s (lstat: %v)", basket, err)
	}
}
