package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestMountedSubtreeRefusalOnRealMount is AC-11 on a mount the kernel knows about.
//
// The other test of this rule (in checks_test.go) hands the check a synthetic mount table,
// which proves the logic and proves nothing about the promise AC-11 makes: that a subtree
// somebody else mounted is not carried away. So this test makes a real mount. It cannot do
// that in its own process — mounting needs privileges this program never asks for, and a
// mount made as root somewhere else on the machine would be a mount the user has to live
// with. The test therefore re-runs itself under `unshare -m -r`, which gives a private
// mount namespace: the tmpfs and the bind mount inside it are visible to the kernel in this
// process and to nobody else, and they disappear when the process exits. Nothing here can
// outlive the test, which is the property that makes a real mount acceptable in a test at
// all.
//
// The refusal cases are the interesting ones because they are the ones that must not move
// anything. The third case is a promise in the other direction — with
// --allow-mounted-subtrees the tree moves and the warning is printed — and it holds only
// because the kernel renames a directory *including* what is mounted under it. That was
// measured on this machine rather than assumed: the data under the mount comes with the
// directory, and the mount point itself is left behind empty. The child unmounts what it
// mounted before the fixtures clean up, because removing a directory that still has a
// mount in it fails with EBUSY.
func TestMountedSubtreeRefusalOnRealMount(t *testing.T) {
	if os.Getenv(mountNSTestEnv) == "1" {
		runMountedSubtreeCases(t)
		return
	}
	if os.Getenv(mountNSTestEnv) != "" {
		t.Fatalf("%s is set to something this test did not set: %q",
			mountNSTestEnv, os.Getenv(mountNSTestEnv))
	}

	unshare := requireMountNamespace(t)
	base, err := os.MkdirTemp("", "trash-ac11-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Logf("cleanup %s: %v", base, err)
		}
	})

	// The child re-runs this very test inside the namespace, and only that test: a full
	// suite inside the namespace would re-enter here for every other test as well.
	cmd := exec.Command(unshare, "-m", "-r", os.Args[0],
		"-test.run", "^TestMountedSubtreeRefusalOnRealMount$", "-test.v", "true")
	cmd.Env = append(os.Environ(), mountNSTestEnv+"=1", mountNSTestDirEnv+"="+base)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), " FAIL:") {
		t.Errorf("the namespace child failed (%v):\n%s", err, out)
		return
	}
	if strings.Contains(string(out), " SKIP:") {
		// AC-11 without a real mount is not AC-11: the synthetic-table test covers the
		// logic and proves nothing about the promise, so a child that could not mount has
		// to leave the gate as a skip rather than as a pass.
		t.Skipf("the namespace child skipped, so no real mount was tested:\n%s", out)
	}
	t.Logf("namespace child said:\n%s", out)

	// Nothing the child mounted is visible here, and nothing it created is left at a
	// shared root: the basket it used is gone with its namespace.
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", base); n != 0 {
		t.Errorf("%d mount entries under %s are visible outside the namespace", n, base)
	}
}

// mountNSTestEnv marks the child process; mountNSTestDirEnv carries the directory the
// child works in. Both are read only by this test.
const (
	mountNSTestEnv    = "TRASH_TEST_MOUNT_NS_CHILD"
	mountNSTestDirEnv = "TRASH_TEST_MOUNT_NS_DIR"
)

// requireMountNamespace returns the unshare binary, or skips the test when this machine
// will not hand out a mount namespace.
//
// Looking the binary up is not the question. A process that is already inside a user
// namespace without CAP_SYS_ADMIN has unshare on PATH and still cannot make a namespace:
// the kernel answers ENOSPC for a nested user namespace and EPERM for a private mount one.
// Both mean the same thing for the gate — there is no real mount to make — and this file
// already decided the answer for that case: a machine that cannot mount leaves the check a
// skip, never a pass and never a failure. Reaching that decision before the child runs is
// the same judgement, taken one step earlier and with the kernel's own words in the reason.
func requireMountNamespace(t *testing.T) string {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skipf("unshare is not available: %v", err)
	}
	out, err := exec.Command(unshare, "-m", "-r", "true").CombinedOutput()
	if err != nil {
		t.Skipf("no mount namespace on this machine (%v): %s",
			err, strings.TrimSpace(string(out)))
	}
	return unshare
}

// runMountedSubtreeCases is the body of the test inside the private namespace.
func runMountedSubtreeCases(t *testing.T) {
	base := os.Getenv(mountNSTestDirEnv)
	if base == "" {
		t.Fatalf("%s is not set", mountNSTestDirEnv)
	}
	mountBin, err := exec.LookPath("mount")
	if err != nil {
		t.Skipf("mount is not available (%v): no real mount to make", err)
	}
	umountBin, err := exec.LookPath("umount")
	if err != nil {
		t.Skipf("umount is not available (%v): a mount made here could not be cleaned up", err)
	}

	operand := filepath.Join(base, "t")
	inner := filepath.Join(operand, "m")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(operand, "file"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A tmpfs over t/m: a filesystem the operand does not own, which is exactly what
	// FR-29 is about. `--bind` would work too; a second filesystem is the louder case.
	if err := exec.Command(mountBin, "-t", "tmpfs", "tmpfs", inner).Run(); err != nil {
		t.Skipf("cannot mount a tmpfs at %s in a private namespace (%v): "+
			"user namespaces or mounting is disabled on this machine", inner, err)
	}
	// Registered after the fixtures that remove directories, so it runs before them:
	// a mount still in place makes RemoveAll fail with EBUSY.
	t.Cleanup(func() { detachEverythingUnder(t, base, umountBin) })

	// The mount has to be visible to the same reader the engine uses, or the child is
	// testing nothing.
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", inner); n == 0 {
		t.Fatalf("the mount at %s is not in /proc/self/mountinfo: the test would prove nothing", inner)
	}
	if err := os.WriteFile(filepath.Join(inner, "marker"), []byte("mnt"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("refused without the option", func(t *testing.T) {
		basket := testBasketOverride(t, operand, "trash-ac11")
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
		assertOperandIntact(t, operand, inner)
		// A refusal must not leave a basket behind, at a real root or anywhere else.
		if _, err := lstatPath(basket); !os.IsNotExist(err) {
			t.Errorf("the refusal created %s (lstat: %v)", basket, err)
		}
	})

	t.Run("--one-file-system adds its name to the reason", func(t *testing.T) {
		testBasketOverride(t, operand, "trash-ac11ofs")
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
		assertOperandIntact(t, operand, inner)
	})

	t.Run("allowed with the option, with a warning", func(t *testing.T) {
		basket := testBasketOverride(t, operand, "trash-ac11allow")
		// Registered after the fixture's own cleanup, so it runs before it (cleanups run
		// in reverse): when the tree moves, the mount moves into the basket with it, and
		// removing a directory that still holds a mount fails with EBUSY. This is the
		// ordering that a failed run discovers the hard way, by leaving a basket at /tmp.
		t.Cleanup(func() { detachEverythingUnder(t, basket, umountBin) })
		uid := strconv.Itoa(os.Getuid())
		code, out, errOut := runOnce(t, "--allow-mounted-subtrees", "-v", "-r", operand)
		if code != exitOK {
			t.Fatalf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
		}
		// FR-29's warning names the mount that comes along, in the order
		// "<mount> will travel with <operand>".
		wantWarning := "trash: warning: " + quoteName(inner) + " will travel with " +
			quoteName(operand) + "\n"
		if !strings.Contains(errOut, wantWarning) {
			t.Errorf("stderr = %q, want it to contain %q", errOut, wantWarning)
		}
		// The warning is a diagnostic (stderr), the -v line is the program's own answer
		// (stdout): the two channels are separated everywhere else, and this is where a
		// user reads both.
		if !strings.Contains(out, "trashed "+quoteName(operand)+" -> ") {
			t.Errorf("stdout = %q, want the -v line of a move that happened", out)
		}
		if _, err := lstatPath(operand); !os.IsNotExist(err) {
			t.Errorf("%s is still in place: the tree did not move", operand)
		}
		// The tree arrived whole, the mounted directory included: the kernel renamed the
		// directory with the mount on it, so the data under the mount is inside the
		// basket under the name the run gave the directory.
		moved := movedNames(t, filepath.Join(basket, uid))
		if len(moved) != 1 || !strings.HasSuffix(moved[0], "-t") {
			t.Fatalf("the basket holds %v, want the moved directory under one -t name", moved)
		}
		if _, err := lstatPath(filepath.Join(basket, uid, moved[0], "file")); err != nil {
			t.Errorf("the plain file did not come with the directory: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(basket, uid, moved[0], "m", "marker"))
		if err != nil || string(data) != "mnt" {
			t.Errorf("the mounted content after the move = %q, %v, want %q", data, err, "mnt")
		}
	})
}

// assertOperandIntact checks the half of AC-11 that says `t` is intact: the directory, its
// plain file and the directory the mount sits on are all where they were.
func assertOperandIntact(t *testing.T, operand, inner string) {
	t.Helper()
	for _, p := range []string{operand, filepath.Join(operand, "file"), inner} {
		if _, err := lstatPath(p); err != nil {
			t.Errorf("%s: %v: the refusal touched the operand", p, err)
		}
	}
}

// countMountEntriesUnder counts the lines of a mount table whose mount point is at or below
// prefix. It reads a file rather than a mount table parsed by the program under test, so it
// stays an independent witness.
func countMountEntriesUnder(t *testing.T, table, prefix string) int {
	t.Helper()
	data, err := os.ReadFile(table)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mp := strings.ReplaceAll(fields[4], `\040`, " ")
		if mp == prefix || strings.HasPrefix(mp, prefix+"/") {
			n++
		}
	}
	return n
}

// detachEverythingUnder unmounts everything mounted at or below root, deepest first. It is
// the cleanup of a test, not a feature: the mounts it removes are the ones this file made
// inside a namespace that nothing else can see.
func detachEverythingUnder(t *testing.T, root, umount string) {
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
	// Deepest first: a mount that has another one under it cannot be detached.
	for i := len(points); i > 0; i-- {
		for j := 0; j+1 < i; j++ {
			if len(points[j]) < len(points[j+1]) {
				points[j], points[j+1] = points[j+1], points[j]
			}
		}
	}
	for _, mp := range points {
		if err := exec.Command(umount, "-l", mp).Run(); err != nil {
			// A lazy detach is what a cleanup wants; if even that is refused, the
			// namespace is going away anyway, so say so rather than fail the test.
			t.Logf("detach %s: %v", mp, err)
		}
	}
}

// TestBasketOfANestedMountIsInTheNestedFilesystem is the second case AC-8 names, and
// until 1d it was the case no test reached: everything else about the root choice ran on
// filesystems that are mounted once, at their own mount point. A *nested* mount is where
// a fallback that stops too early shows up — a program that resolves the root by walking
// up to the first directory that looks like one puts the basket on /tmp and the object on
// the nested filesystem, which is the entry that lives on a partition nobody meant it to
// live on (FR-20, FR-21).
//
// AC-8 illustrates this with a dataset mounted inside another dataset, and this machine
// has one. The test does not use it: creating a directory inside somebody's live project
// to satisfy a test is not a price worth paying, and the rule does not care which
// filesystem it is. So the namespace gets two tmpfs mounts, one over the other, and the
// witness is the device number — which cannot be faked by our own idea of where the root
// is.
func TestBasketOfANestedMountIsInTheNestedFilesystem(t *testing.T) {
	if os.Getenv(nestedMountEnv) == "1" {
		runNestedMountCase(t)
		return
	}
	if os.Getenv(nestedMountEnv) != "" {
		t.Fatalf("%s is set to something this test did not set: %q",
			nestedMountEnv, os.Getenv(nestedMountEnv))
	}
	unshare := requireMountNamespace(t)
	base, err := os.MkdirTemp("", "trash-ac8n-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Logf("cleanup %s: %v", base, err)
		}
	})
	cmd := exec.Command(unshare, "-m", "-r", os.Args[0],
		"-test.run", "^TestBasketOfANestedMountIsInTheNestedFilesystem$", "-test.v", "true")
	cmd.Env = append(os.Environ(), nestedMountEnv+"=1", mountNSTestDirEnv+"="+base)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), " FAIL:") {
		t.Errorf("the namespace child failed (%v):\n%s", err, out)
		return
	}
	if strings.Contains(string(out), " SKIP:") {
		// The child said why it could not make the mounts. Reporting this as a pass
		// would be the one failure mode a gate must not have: the AC would be counted
		// as covered by a test that ran nothing.
		t.Skipf("the namespace child skipped, so the nested mount was not tested:\n%s", out)
	}
	t.Logf("namespace child said:\n%s", out)
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", base); n != 0 {
		t.Errorf("%d mount entries under %s survive the namespace", n, base)
	}
}

const nestedMountEnv = "TRASH_TEST_NESTED_MOUNT_CHILD"

// runNestedMountCase is the nested case inside the private namespace.
func runNestedMountCase(t *testing.T) {
	base := os.Getenv(mountNSTestDirEnv)
	if base == "" {
		t.Fatalf("%s is not set", mountNSTestDirEnv)
	}
	mountBin, err := exec.LookPath("mount")
	if err != nil {
		t.Skipf("mount is not available (%v)", err)
	}
	umountBin, err := exec.LookPath("umount")
	if err != nil {
		t.Skipf("umount is not available (%v)", err)
	}

	outer := filepath.Join(base, "outer")
	if err := os.MkdirAll(outer, 0o700); err != nil {
		t.Fatal(err)
	}
	mountTmpfs := func(dir string) {
		t.Helper()
		if err := exec.Command(mountBin, "-t", "tmpfs", "tmpfs", dir).Run(); err != nil {
			t.Skipf("cannot mount a tmpfs at %s (%v)", dir, err)
		}
	}
	mountTmpfs(outer)
	// The inner directory is made *after* the outer tmpfs is mounted: before that it
	// would live on the filesystem underneath and be hidden by the mount, and the second
	// mount would have no mount point to find.
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	mountTmpfs(inner)
	// Detach before anything removes a directory under base.
	t.Cleanup(func() { detachEverythingUnder(t, base, umountBin) })
	for _, d := range []string{outer, inner} {
		if n := countMountEntriesUnder(t, "/proc/self/mountinfo", d); n == 0 {
			t.Fatalf("%s is not a mount in /proc/self/mountinfo: the test would prove nothing", d)
		}
	}

	victim := filepath.Join(inner, "file")
	if err := os.WriteFile(victim, []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The name is set here rather than through testBasketOverride on purpose: that helper
	// asks fsRootOf where it thinks the root is, and this test is about whether fsRootOf
	// is right. Everything else about the fixture is the same — a pid-suffixed name, so a
	// run that dies leaves nothing a later run would pick up, and the basket lives inside
	// a tmpfs that dies with the namespace.
	name := "trash-ac8n-" + strconv.Itoa(os.Getpid())
	t.Setenv(trashDirNameVar, name)
	uid := strconv.Itoa(os.Getuid())

	code, out, errOut := runOnce(t, "-v", victim)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, exitOK, out, errOut)
	}

	nestedBasket := filepath.Join(inner, name)
	otherBasket := filepath.Join(base, name)
	if _, err := lstatPath(filepath.Join(nestedBasket, uid)); err != nil {
		t.Errorf("no basket under the nested mount %s: %v", nestedBasket, err)
	}
	if _, err := lstatPath(otherBasket); !os.IsNotExist(err) {
		t.Errorf("a basket was built at %s, outside the nested filesystem: %v", otherBasket, err)
	}
	// The device is the witness. The basket is on the same filesystem as the directory
	// that was mounted last, not on the one above it or on /tmp.
	nestedSt, err1 := lstatPath(inner)
	basketSt, err2 := lstatPath(nestedBasket)
	baseSt, err3 := lstatPath(base)
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatalf("stat: inner %v, basket %v, base %v", err1, err2, err3)
	}
	if basketSt.Dev != nestedSt.Dev {
		t.Errorf("the basket is on device %d, the nested mount is %d: the object moved to another filesystem",
			basketSt.Dev, nestedSt.Dev)
	}
	if basketSt.Dev == baseSt.Dev {
		t.Errorf("the basket is on the same device as %s: the nested mount was not chosen as the root", base)
	}
	moved := movedNames(t, filepath.Join(nestedBasket, uid))
	if len(moved) != 1 {
		t.Fatalf("the basket of the nested filesystem holds %v, want the one moved object", moved)
	}
	if data, err := os.ReadFile(filepath.Join(nestedBasket, uid, moved[0])); err != nil || string(data) != "nested" {
		t.Errorf("the moved object holds %q, %v, want %q", data, err, "nested")
	}
}
