package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// AC-29 on real mounts (stage 7, substep 7d).
//
// The tests of listall_test.go enumerate a fixture table, which is what makes them run
// anywhere and repeat: the set of filesystems does not depend on the machine. They prove
// nothing about the table the program actually reads, and that is the half this file is
// for — two tmpfs in a private mount namespace, each with its own basket, listed by one
// command. The shape of the scaffold is the one mountns_test.go uses for AC-11 and the
// nested-mount case: the test re-runs itself under `unshare -m -r`, and the child that
// cannot mount leaves the gate as a skip rather than as a pass, because an AC about real
// filesystems counted as covered by a test that mounted nothing is the failure mode a gate
// must not have.
//
// Everything happens inside the namespace: the mounts die with it, and the directories
// under the base are removed by the fixtures of the parent. Nothing is mounted in the real
// table, and nothing is written outside the namespace.

const allFsMountEnv = "TRASH_TEST_ALLFS_MOUNT_CHILD"

// TestAC29AllFsOnRealMounts is the parent half: it makes the namespace, runs the child and
// checks that nothing of it survived.
func TestAC29AllFsOnRealMounts(t *testing.T) {
	if os.Getenv(allFsMountEnv) == "1" {
		runAllFsMountCase(t)
		return
	}
	if os.Getenv(allFsMountEnv) != "" {
		t.Fatalf("%s is set to something this test did not set: %q",
			allFsMountEnv, os.Getenv(allFsMountEnv))
	}

	unshare := requireMountNamespace(t)
	base, err := os.MkdirTemp("", "trash-ac29-")
	if err != nil {
		t.Fatal(err)
	}
	// A basket this test caused and did not remove is a leak at the root of TMPDIR, and a
	// leak reported with t.Logf is a leak the gate finds only on its own hygiene line —
	// after the run, with the process gone and no way to tell which step left it. The name
	// is this test's own, so anything new under TMPDIR with this prefix while this test runs
	// is something this run caused: name it, and remove it. Nothing is mounted in the
	// parent's namespace, so removing base has nothing to fail on.
	before := trashAcDirs(t)
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Errorf("cannot remove %s, this test left it behind: %v", base, err)
		}
		for name := range trashAcDirs(t) {
			if before[name] {
				continue
			}
			path := filepath.Join(os.TempDir(), name)
			t.Errorf("this test left %s behind at the root of TMPDIR", path)
			if err := os.RemoveAll(path); err != nil {
				t.Errorf("cannot remove %s: %v", path, err)
			}
		}
	})

	cmd := exec.Command(unshare, "-m", "-r", os.Args[0],
		"-test.run", "^TestAC29AllFsOnRealMounts$", "-test.v", "true")
	cmd.Env = append(os.Environ(), allFsMountEnv+"=1", mountNSTestDirEnv+"="+base)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), " FAIL:") {
		t.Errorf("the namespace child failed (%v):\n%s", err, out)
		return
	}
	if strings.Contains(string(out), " SKIP:") {
		t.Skipf("the namespace child skipped, so no real filesystem was listed:\n%s", out)
	}
	t.Logf("namespace child said:\n%s", out)

	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", base); n != 0 {
		t.Errorf("%d mount entries under %s are visible outside the namespace", n, base)
	}
}

// trashAcDirs lists the directories of this test's own name in the root of TMPDIR. The
// prefix and the pattern come from the test itself, so the listing cannot pick up another
// test's scratch: the name carries this run's process id where a basket is concerned, and
// the random suffix of a temp directory where a base is.
func trashAcDirs(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Errorf("cannot read %s: %v", os.TempDir(), err)
		return nil
	}
	found := map[string]bool{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "trash-ac29-") {
			found[e.Name()] = true
		}
	}
	return found
}

// runAllFsMountCase is the child: two filesystems, one basket in each, one listing.
func runAllFsMountCase(t *testing.T) {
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
		t.Skipf("umount is not available (%v): a mount made here could not be cleaned up", err)
	}

	one := filepath.Join(base, "one")
	two := filepath.Join(base, "two")
	for _, dir := range []string{one, two} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command(mountBin, "-t", "tmpfs", "tmpfs", dir).Run(); err != nil {
			t.Skipf("cannot mount a tmpfs at %s in a private namespace (%v): "+
				"user namespaces or mounting is disabled on this machine", dir, err)
		}
	}
	// Registered first and run last, which is what a mount needs: the unmount has to happen
	// before anything else this test registered, and t.Cleanup runs in the reverse order of
	// registration. Nothing here removes the directories under base — the parent does, after
	// the namespace is gone — so the order matters for the mount and not for a fixture.
	t.Cleanup(func() { detachEverythingUnder(t, base, umountBin) })
	for _, dir := range []string{one, two} {
		if n := countMountEntriesUnder(t, "/proc/self/mountinfo", dir); n == 0 {
			t.Fatalf("%s is not a mount in /proc/self/mountinfo: the test would prove nothing", dir)
		}
	}

	// The basket name is set here rather than through testBasketOverride: that helper asks
	// fsRootOf where the root is, and this test is about the enumeration, not about it.
	name := "trash-ac29-" + strconv.Itoa(os.Getpid())
	t.Setenv(trashDirNameVar, name)

	// The basket of a moved object belongs to the filesystem of that object (FR-20, D-3),
	// and the listing below reads it from there. A mutant that breaks the resolution of a
	// filesystem's root can make the program create the basket somewhere else — at the root
	// of TMPDIR, where this fixture's scratch lives — and such a basket outlives the
	// namespace, outlives the run and turns the gate red on its hygiene line instead of on
	// this test. The name is this test's own, built from its own PID, so the one path
	// outside the mounts that this run can have caused is known.
	//
	// Registered here and not checked in the body of the test: the moves below end in
	// t.Fatalf, and the run that leaks is exactly the run that fails there. A cleanup runs
	// on every exit path, including the failure it is watching for.
	leaked := filepath.Join(os.TempDir(), name)
	t.Cleanup(func() {
		if _, err := os.Stat(leaked); err == nil {
			t.Errorf("the basket of a moved object was created at %s, outside the filesystem of the object", leaked)
			if err := os.RemoveAll(leaked); err != nil {
				t.Errorf("cannot remove the basket this test caused at %s: %v", leaked, err)
			}
		}
	})

	for _, dir := range []string{one, two} {
		file := filepath.Join(dir, "file")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runFrom(t, dir, "-v", file)
		if code != exitOK {
			t.Fatalf("moving %s: exit = %d, stdout %q, stderr %q", file, code, out, errOut)
		}
	}

	// Both filesystems, one command, from a directory that is on neither of them.
	code, out, errOut := runFrom(t, base, "--list", "--all-fs")
	if code != exitOK {
		t.Fatalf("--list --all-fs exit = %d, want %d (stderr %q)", code, exitOK, errOut)
	}
	for _, want := range []string{one, two} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not name the basket of %s:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "2 baskets") {
		t.Errorf("the listing does not count two baskets:\n%s", out)
	}
	t.Logf("--list --all-fs said:\n%s", out)
	// One line of D-19 per basket, and the total after them.
	if n := strings.Count(out, "trash: "); n != 2 {
		t.Errorf("printed %d lines of D-19, want one per basket:\n%s", n, out)
	}

	// `--list --all` stays on one filesystem: it is the listing of the filesystem the
	// working directory is on, which is neither of the two tmpfs.
	code, narrow, errOut := runFrom(t, base, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all exit = %d, want %d (stderr %q)", code, exitOK, errOut)
	}
	for _, unwanted := range []string{one, two} {
		if strings.Contains(narrow, unwanted) {
			t.Errorf("--list --all reached past its own filesystem to %s:\n%s", unwanted, narrow)
		}
	}
	if strings.Contains(narrow, "baskets") {
		t.Errorf("--list --all carries a total of several filesystems:\n%s", narrow)
	}
}
