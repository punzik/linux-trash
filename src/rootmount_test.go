package main

// FR-29 with a real mount made by real root (stage 5d of dev/stage5.md).
//
// The rule itself — a mount point strictly inside the operand refuses the move unless
// --allow-mounted-subtrees says otherwise — is proved in the gate by
// TestMountedSubtreeRefusalOnRealMount, which makes its tmpfs inside `unshare -m -r` and
// therefore runs in the ordinary suite — where the caller is uid 1000 and the child of the
// namespace is root only inside it. What that fixture cannot offer is a
// mount made the way a user makes one: by root, outside any user namespace, on a filesystem
// that is not a tmpfs born seconds ago.
//
// That case needs CAP_SYS_ADMIN, which the gate container does not have (`--user 0` there is
// root without it), and a mount namespace of its own: a mount left in the machine's own table
// at a real path is exactly the debris this project forbids, and a SIGKILL between the mount
// and the cleanup would leave it there. So the test refuses to run in the mount table of pid
// 1, refuses to run without a disk the caller granted in TRASH_TEST_DISK_ROOT, and skips as
// root when the kernel answers EPERM for the tmpfs — saying which of the three happened,
// because "no root", "no namespace", "no disk to work on" and "no privilege to mount" are
// different holes. It runs green on the disposable VM under `run-root-tests.sh`, which
// provides the namespace and the loop-mounted disk; the gate's evidence for FR-29 is the
// namespace test above, and this file is not part of the `root` step for exactly that reason.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestAC11MountedSubtreeUnderRealRoot(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skipf("a mount made by real root needs root: this run is uid %d", os.Getuid())
	}
	if !hasOwnMountNamespace(t) {
		t.Skipf("this run shares the mount table of pid 1: a mount made here would outlive the " +
			"test, so the case needs a private mount namespace (run-root-tests.sh makes one)")
	}
	disk := filepath.Clean(os.Getenv(diskRootEnv))
	if disk == "" || disk == "." {
		// The basket of the operand lives at the root of *its* filesystem. Without a granted
		// disk that root is whatever holds the temporary directory — on many machines "/".
		t.Skipf("%s is not set: no granted filesystem to mount on and to keep the basket in",
			diskRootEnv)
	}
	// Granted is not enough: the basket lands at the root of the granted directory's
	// filesystem, and a granted directory that is just a part of "/" would put it in "/".
	// The witness is the mount table, read here and not through the program under test.
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", disk); n == 0 {
		t.Skipf("%s is not a mount point here: the basket of an operand below it would land "+
			"outside it (at / on this machine), so there is no granted filesystem to use", disk)
	}
	base, err := os.MkdirTemp(disk, "trash-ac11root-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		unmountEverythingUnder(t, base)
		if err := os.RemoveAll(base); err != nil {
			t.Logf("cleanup %s: %v", base, err)
		}
	})

	operand := filepath.Join(base, "t")
	inner := filepath.Join(operand, "m")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(operand, "file"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The mount, and the reason to skip when there is none: a container without
	// CAP_SYS_ADMIN refuses with EPERM, and that is not a failure of the product.
	if err := syscall.Mount("tmpfs", inner, "tmpfs", 0, ""); err != nil {
		if errnoOf(err) == syscall.EPERM {
			t.Skipf("cannot mount a tmpfs at %s as uid 0 (%v): no CAP_SYS_ADMIN here, "+
				"so the real-root case of FR-29 is the VM's", inner, err)
		}
		// Any other errno is about the fixture, not about privilege, and saying
		// "no CAP_SYS_ADMIN" over EROFS would send the reader to the wrong problem.
		t.Skipf("cannot mount a tmpfs at %s (%v): no real mount to test FR-29 on", inner, err)
	}
	t.Cleanup(func() { unmountEverythingUnder(t, base) })
	// The mount has to be visible to the same reader the engine uses, or the rest of the
	// test proves nothing.
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", inner); n == 0 {
		t.Fatalf("the mount at %s is not in /proc/self/mountinfo", inner)
	}
	if err := os.WriteFile(filepath.Join(inner, "marker"), []byte("mnt"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The basket is the one of the filesystem the operand is on; its root is found the way
	// the product finds it, so the assertions read the path the run itself used. Each case
	// gets a basket name of its own, so the subtests below cannot count each other's moves.
	sel, err := fsRootOf(operand)
	if err != nil {
		t.Fatalf("fsRootOf(%s): %v", operand, err)
	}
	nameFor := func(t *testing.T, suffix string) string {
		t.Helper()
		name := "trash-ac11root-" + suffix + "-" + strconv.Itoa(os.Getpid())
		t.Setenv(trashDirNameVar, name)
		basket := filepath.Join(sel.root, name)
		t.Cleanup(func() {
			unmountEverythingUnder(t, basket)
			if err := os.RemoveAll(basket); err != nil {
				t.Logf("cleanup %s: %v", basket, err)
			}
		})
		return basket
	}
	// The basket of the tmpfs cases goes through nameFor as well: the mount travels into it
	// with the moved directory, and a RemoveAll under a live mount fails with EBUSY and
	// leaves the tree behind.
	basket := nameFor(t, "tmpfs")

	t.Run("refused without the option", func(t *testing.T) {
		code, out, errOut := runOnce(t, "-r", operand)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty", out)
		}
		want := "trash: cannot move " + quoteName(operand) +
			": contains mounted directory " + quoteName(inner) +
			" (use --allow-mounted-subtrees)\n"
		if errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
		// Nothing moved, and the data under the mount is where it was.
		for _, p := range []string{operand, filepath.Join(operand, "file"), inner, filepath.Join(inner, "marker")} {
			if _, err := lstatPath(p); err != nil {
				t.Errorf("%s: %v: the refusal touched the operand", p, err)
			}
		}
		if _, err := lstatPath(basket); !os.IsNotExist(err) {
			t.Errorf("the refusal created the basket %s (lstat: %v)", basket, err)
		}
	})

	t.Run("--one-file-system adds its name to the reason", func(t *testing.T) {
		code, _, errOut := runOnce(t, "--one-file-system", "-r", operand)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		want := "trash: cannot move " + quoteName(operand) +
			": contains mounted directory " + quoteName(inner) +
			" (use --allow-mounted-subtrees) (implied by --one-file-system)\n"
		if errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
	})

	t.Run("allowed with the option, with a warning", func(t *testing.T) {
		uid := strconv.Itoa(os.Getuid())
		code, out, errOut := runOnce(t, "--allow-mounted-subtrees", "-v", "-r", operand)
		if code != exitOK {
			t.Fatalf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
		}
		// FR-29's warning, in its fixed shape: the mount that comes along, named before
		// the operand it travels with.
		wantWarning := "trash: warning: " + quoteName(inner) + " will travel with " +
			quoteName(operand) + "\n"
		if !strings.Contains(errOut, wantWarning) {
			t.Errorf("stderr = %q, want it to contain %q", errOut, wantWarning)
		}
		if !strings.Contains(out, "trashed "+quoteName(operand)+" -> ") {
			t.Errorf("stdout = %q, want the -v line of a move that happened", out)
		}
		if _, err := lstatPath(operand); !os.IsNotExist(err) {
			t.Errorf("%s is still in place: the tree did not move", operand)
		}
		// The tree arrived whole, mounted directory included, and the content under the
		// mount is readable where it landed: the claim "travels with" is about bytes, not
		// about the mount table.
		moved := movedNames(t, filepath.Join(basket, uid))
		if len(moved) != 1 || !strings.HasSuffix(moved[0], "-t") {
			t.Fatalf("the basket holds %v, want the moved directory under one -t name", moved)
		}
		landed := filepath.Join(basket, uid, moved[0])
		if _, err := lstatPath(filepath.Join(landed, "file")); err != nil {
			t.Errorf("the plain file did not come with the directory: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(landed, "m", "marker"))
		if err != nil || string(data) != "mnt" {
			t.Errorf("the mounted content after the move = %q, %v, want %q", data, err, "mnt")
		}
	})

	// The second shape of a mount inside the operand: a bind mount of the same filesystem.
	// FR-29 says nothing about devices — the rule is textual, "a mount point strictly inside
	// the operand" — and a bind is where a check that quietly compared st_dev would let a
	// subtree through while every device-differing case passed.
	t.Run("a bind mount of the same filesystem", func(t *testing.T) {
		operand2 := filepath.Join(base, "t2")
		src := filepath.Join(operand2, "payload")
		mnt := filepath.Join(operand2, "b")
		if err := os.MkdirAll(src, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(mnt, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "deep"), []byte("bound"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mount(src, mnt, "", syscall.MS_BIND, ""); err != nil {
			t.Fatalf("bind mount %s at %s: %v", src, mnt, err)
		}
		t.Cleanup(func() { unmountEverythingUnder(t, base) })
		// The same witness the tmpfs case uses, from the kernel's table and not from the
		// returned errno: a bind that did not appear there would make the refusal below a
		// statement about nothing.
		if n := countMountEntriesUnder(t, "/proc/self/mountinfo", mnt); n != 1 {
			t.Fatalf("the bind at %s is %d entries in /proc/self/mountinfo, want 1", mnt, n)
		}
		operandDev, err := statDev(operand2)
		if err != nil {
			t.Fatal(err)
		}
		if mountDev, err := statDev(mnt); err != nil || mountDev != operandDev {
			t.Fatalf("the bind is on device %d, the operand on %d (%v): the case would not be the same-filesystem one",
				mountDev, operandDev, err)
		}

		basket2 := nameFor(t, "bind")
		code, _, errOut := runOnce(t, "-r", operand2)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		want := "trash: cannot move " + quoteName(operand2) +
			": contains mounted directory " + quoteName(mnt) +
			" (use --allow-mounted-subtrees)\n"
		if errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
		if _, err := lstatPath(filepath.Join(mnt, "deep")); err != nil {
			t.Errorf("%s: %v: the refusal touched the bound content", mnt, err)
		}

		code, out, errOut := runOnce(t, "--allow-mounted-subtrees", "-v", "-r", operand2)
		if code != exitOK {
			t.Fatalf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
		}
		wantWarning := "trash: warning: " + quoteName(mnt) + " will travel with " +
			quoteName(operand2) + "\n"
		if !strings.Contains(errOut, wantWarning) {
			t.Errorf("stderr = %q, want it to contain %q", errOut, wantWarning)
		}
		if !strings.Contains(out, "trashed "+quoteName(operand2)+" -> ") {
			t.Errorf("stdout = %q, want the -v line of a move that happened", out)
		}
		moved := movedNames(t, filepath.Join(basket2, strconv.Itoa(os.Getuid())))
		if len(moved) != 1 || !strings.HasSuffix(moved[0], "-t2") {
			t.Fatalf("the basket holds %v, want the moved directory under one -t2 name", moved)
		}
		data, err := os.ReadFile(filepath.Join(basket2, strconv.Itoa(os.Getuid()), moved[0], "b", "deep"))
		if err != nil || string(data) != "bound" {
			t.Errorf("the bound content after the move = %q, %v, want %q", data, err, "bound")
		}
	})
}

// hasOwnMountNamespace reports whether this process is in a mount table of its own, which is
// what keeps a mount made here out of the machine's table (`unshare -m` without
// --propagation shared is what the runner does; a private table cannot push anything out).
// The witness is the namespace identity the kernel gives it, compared with the one of pid 1.
func hasOwnMountNamespace(t *testing.T) bool {
	t.Helper()
	mine, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		t.Fatalf("readlink /proc/self/ns/mnt: %v", err)
	}
	init, err := os.Readlink("/proc/1/ns/mnt")
	if err != nil {
		t.Fatalf("readlink /proc/1/ns/mnt: %v", err)
	}
	return mine != init
}

// unmountEverythingUnder detaches every mount at or below root, deepest first. It is the
// cleanup of this test, not a feature: what it unmounts is what the test itself mounted.
func unmountEverythingUnder(t *testing.T, root string) {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Logf("read mountinfo for cleanup: %v", err)
		return
	}
	var points []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mp := strings.ReplaceAll(fields[4], `\040`, " ")
		if mp == root || strings.HasPrefix(mp, root+"/") {
			points = append(points, mp)
		}
	}
	// Deepest first: a mount with another one under it cannot be detached.
	for i := 0; i < len(points); i++ {
		for j := i + 1; j < len(points); j++ {
			if len(points[j]) > len(points[i]) {
				points[i], points[j] = points[j], points[i]
			}
		}
	}
	for _, mp := range points {
		if err := syscall.Unmount(mp, syscall.MNT_DETACH); err != nil {
			t.Logf("detach %s: %v", mp, err)
		}
	}
}
