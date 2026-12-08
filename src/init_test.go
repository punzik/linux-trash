package main

// AC-12: --init makes the basket the way FR-25 names it, refuses the baskets and the
// users that are not it (FR-26, FR-57), and does all of that from root and only from
// root.
//
// The positive half needs uid 0 and it cannot get it in its own process: the suite
// runs unprivileged on purpose (the Dockerfile's USER gate), and a basket at / of a
// shared machine is not a fixture. So the test re-runs itself under `unshare -m -r`
// — the pattern mountns_test.go set for AC-11 and AC-8 — which maps the calling uid
// to 0 inside a private mount namespace, and mounts a real tmpfs there: the kernel
// answers for the mode bits, not this program's idea of them. Nothing the child makes
// can outlive it.
//
// The negative halves need the opposite: --init refused as non-root is a claim about
// the unprivileged run, and the suite's uid 1000 is exactly that run.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	rootNSTestEnv    = "TRASH_TEST_ROOT_NS_CHILD"
	rootNSTestDirEnv = "TRASH_TEST_ROOT_NS_DIR"
)

// runAsMappedRoot runs body inside a private mount namespace with a root mapping, or in
// this process when the namespace child has already taken over. The body is the test's
// own: it runs as uid 0 with a mount table the kernel wrote, and whatever it mounts is
// detached before the fixtures go. The fixture lives here, in the first test that needed
// it; the ENOSPC test of AC-24 uses it for the same reason (a filesystem it can fill).
func runAsMappedRoot(t *testing.T, body func(t *testing.T)) {
	t.Helper()
	if os.Getenv(rootNSTestEnv) == "1" {
		body(t)
		return
	}
	if os.Getenv(rootNSTestEnv) != "" {
		t.Fatalf("%s is set to something this test did not set: %q",
			rootNSTestEnv, os.Getenv(rootNSTestEnv))
	}
	unshare := requireMountNamespace(t)
	base, err := os.MkdirTemp("", "trash-ac12-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Logf("cleanup %s: %v", base, err)
		}
	})
	cmd := exec.Command(unshare, "-m", "-r", os.Args[0],
		"-test.run", "^"+t.Name()+"$", "-test.v", "true")
	cmd.Env = append(os.Environ(), rootNSTestEnv+"=1", rootNSTestDirEnv+"="+base)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), " FAIL:") {
		t.Errorf("the namespace child failed (%v):\n%s", err, out)
		return
	}
	// Only the top-level test's own SKIP skips the parent: a subtest that skips has
	// already said why in the child's log, and the rest of the test ran — swallowing the
	// whole test over one subtest would hide the cases that did run (the sibling of the
	// mountns rule, which has no subtests and may skip on any SKIP).
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "--- SKIP: "+t.Name()+" ") {
			t.Skipf("the namespace child skipped, so AC-12 was not tested:\n%s", out)
		}
	}
	t.Logf("namespace child said:\n%s", out)
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", base); n != 0 {
		t.Errorf("%d mount entries under %s are visible outside the namespace", n, base)
	}
}

// mountTmpfs mounts a fresh tmpfs under base and returns the mount point. The mount is
// real, the table entry is the kernel's, and fsRootOf finds it the way it finds every
// partition — there is no synthetic table in these tests. Options go to mount(8) as they
// are written: a size limit is how the ENOSPC test of AC-24 makes the filesystem run out.
func mountTmpfs(t *testing.T, base, name string, opts ...string) string {
	t.Helper()
	dir := filepath.Join(base, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mountBin, err := exec.LookPath("mount")
	if err != nil {
		t.Skipf("mount is not available (%v): no real mount to make", err)
	}
	args := []string{"-t", "tmpfs"}
	if len(opts) > 0 {
		args = append(args, "-o", strings.Join(opts, ","))
	}
	args = append(args, "tmpfs", dir)
	if err := exec.Command(mountBin, args...).Run(); err != nil {
		t.Skipf("cannot mount a tmpfs at %s in a private namespace (%v)", dir, err)
	}
	umountBin, err := exec.LookPath("umount")
	if err != nil {
		t.Fatalf("mount worked but umount is missing: the fixture could not be cleaned")
	}
	// Registered after the fixtures that remove directories, so it runs before them.
	t.Cleanup(func() { detachEverythingUnder(t, base, umountBin) })
	if n := countMountEntriesUnder(t, "/proc/self/mountinfo", dir); n == 0 {
		t.Fatalf("the mount at %s is not in /proc/self/mountinfo: the test would prove nothing", dir)
	}
	return dir
}

// TestAC12InitMakesStickyRootOwnedBasket is the positive half of AC-12 on a real
// filesystem: --init from uid 0 leaves `.trash` at 1777 root:root and `<uid>` at 0700,
// says with -v what it created, and a second run changes nothing.
func TestAC12InitMakesStickyRootOwnedBasket(t *testing.T) {
	runAsMappedRoot(t, func(t *testing.T) {
		base := os.Getenv(rootNSTestDirEnv)
		if base == "" {
			t.Fatalf("%s is not set", rootNSTestDirEnv)
		}
		if os.Getuid() != 0 {
			t.Fatalf("the child must run as the mapped root, got uid %d", os.Getuid())
		}
		mnt := mountTmpfs(t, base, "mnt")
		data := filepath.Join(mnt, "data")
		if err := os.Mkdir(data, 0o700); err != nil {
			t.Fatal(err)
		}

		// The creation itself: -v names exactly the two components, in order.
		code, out, errOut := runOnce(t, "--init", "-v", data)
		if code != exitOK {
			t.Fatalf("exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		wantOut := "created " + quoteName(filepath.Join(mnt, trashDirName)) + "\n" +
			"created " + quoteName(filepath.Join(mnt, trashDirName, "0")) + "\n"
		if out != wantOut {
			t.Errorf("stdout = %q, want %q", out, wantOut)
		}
		if errOut != "" {
			t.Errorf("stderr = %q, want empty", errOut)
		}

		// The modes and the ownership, from the kernel's own stat.
		trashSt, err := lstatPath(filepath.Join(mnt, trashDirName))
		if err != nil {
			t.Fatal(err)
		}
		if trashSt.Mode&0o7777 != 0o1777 {
			t.Errorf(".trash mode = %04o, want 1777", trashSt.Mode&0o7777)
		}
		if trashSt.Uid != 0 || trashSt.Gid != 0 {
			t.Errorf(".trash owner = %d:%d, want 0:0", trashSt.Uid, trashSt.Gid)
		}
		uidSt, err := lstatPath(filepath.Join(mnt, trashDirName, "0"))
		if err != nil {
			t.Fatal(err)
		}
		if uidSt.Mode&0o7777 != 0o0700 {
			t.Errorf("<uid> mode = %04o, want 0700", uidSt.Mode&0o7777)
		}
		if uidSt.Uid != 0 {
			t.Errorf("<uid> owner = %d, want 0", uidSt.Uid)
		}
		// The journal is not part of the basket preparation: it appears with the first
		// record (FR-40), and --init that created it would have invented a user.
		if _, err := lstatPath(filepath.Join(mnt, trashDirName, "0", indexName)); !os.IsNotExist(err) {
			t.Errorf("--init created the journal: %v", err)
		}

		// Idempotence: the second run is exit 0 without changes, and -v of a run that
		// created nothing says nothing (FR-57, D3-43).
		before, err := lstatPath(filepath.Join(mnt, trashDirName))
		if err != nil {
			t.Fatal(err)
		}
		code, out, errOut = runOnce(t, "--init", "-v", data)
		if code != exitOK {
			t.Fatalf("second --init exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		if out != "" {
			t.Errorf("second --init stdout = %q, want empty", out)
		}
		after, err := lstatPath(filepath.Join(mnt, trashDirName))
		if err != nil {
			t.Fatal(err)
		}
		if before.Ino != after.Ino || before.Mtim != after.Mtim {
			t.Errorf("the second run touched the basket: %v -> %v", before, after)
		}

		// Two operands on one filesystem name one basket: it is created once and
		// reported once (D3-40), on a filesystem where nothing exists yet.
		mnt2 := mountTmpfs(t, base, "mnt2")
		d1 := filepath.Join(mnt2, "one")
		d2 := filepath.Join(mnt2, "two")
		for _, d := range []string{d1, d2} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		code, out, errOut = runOnce(t, "--init", "-v", d1, d2)
		if code != exitOK {
			t.Fatalf("--init with two operands exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		wantOut = "created " + quoteName(filepath.Join(mnt2, trashDirName)) + "\n" +
			"created " + quoteName(filepath.Join(mnt2, trashDirName, "0")) + "\n"
		if out != wantOut {
			t.Errorf("two operands on one filesystem printed %q, want the basket once: %q", out, wantOut)
		}

		// An operand that does not exist yet is still an operand: the mount table
		// answers for the path where the object will be (D3-40).
		missing := filepath.Join(mnt2, "not-there")
		code, out, errOut = runOnce(t, "--init", missing)
		if code != exitOK {
			t.Fatalf("--init of a missing path exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty: the basket was already there", out)
		}
	})
}

// TestAC12RefusesUnsafeBasket is FR-26 through --init: a basket that is not what FR-25
// names is refused with the FR-26 message, and the refusal leaves it as it was — an
// unsafe directory stays unsafe until its owner fixes it, and --init is not that owner.
func TestAC12RefusesUnsafeBasket(t *testing.T) {
	runAsMappedRoot(t, func(t *testing.T) {
		base := os.Getenv(rootNSTestDirEnv)
		if base == "" {
			t.Fatalf("%s is not set", rootNSTestDirEnv)
		}

		t.Run("world-writable without the sticky bit", func(t *testing.T) {
			mnt := mountTmpfs(t, base, "unsafe-world")
			data := filepath.Join(mnt, "data")
			if err := os.Mkdir(data, 0o700); err != nil {
				t.Fatal(err)
			}
			trash := filepath.Join(mnt, trashDirName)
			if err := os.Mkdir(trash, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(trash, 0o777); err != nil {
				t.Fatal(err)
			}
			code, _, errOut := runOnce(t, "--init", data)
			if code != exitFailure {
				t.Errorf("exit = %d, want %d", code, exitFailure)
			}
			if !strings.Contains(errOut, "unsafe trash directory") {
				t.Errorf("stderr = %q, want the FR-26 refusal", errOut)
			}
			// The refusal happens before the mode is set: the unsafe mode survives.
			st, err := lstatPath(trash)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode&0o7777 != 0o777 {
				t.Errorf("the refusal changed the mode to %04o, want it left at 0777", st.Mode&0o7777)
			}
			if _, err := lstatPath(filepath.Join(trash, "0")); !os.IsNotExist(err) {
				t.Errorf("the refusal created the <uid> directory: %v", err)
			}
		})

		// The owner branch of FR-26 ("chown на другого" of AC-12) is not an e2e case here,
		// and the reason is measured rather than assumed: inside `unshare -m -r` the only
		// mapped uid is the caller's, chown to an unmapped one fails with EINVAL, and the
		// setuid newuidmap path fails with EPERM on this kernel and runtime (kernel 6.18 +
		// docker; a map write is only accepted from the process that made the namespace).
		// The case belongs to the root-only suite of stage 5, where trashdir_test.go
		// already sends every owner-mismatch case; the branch itself is pinned by the
		// unit test below until then, and the record is in dev/stage4.md (D4-2) and
		// dev/handoff.md so stage 5 does not rediscover the wall.

		t.Run("the uid directory is a symbolic link", func(t *testing.T) {
			mnt := mountTmpfs(t, base, "unsafe-link")
			data := filepath.Join(mnt, "data")
			if err := os.Mkdir(data, 0o700); err != nil {
				t.Fatal(err)
			}
			// A basket that --init itself made, then the <uid> component replaced with
			// a link — the sabotage AC-12 names, where the move path refuses too.
			if code, _, errOut := runOnce(t, "--init", data); code != exitOK {
				t.Fatalf("the setup --init failed: %d (%s)", code, errOut)
			}
			uidDir := filepath.Join(mnt, trashDirName, "0")
			if err := os.Remove(uidDir); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(data, uidDir); err != nil {
				t.Fatal(err)
			}
			code, _, errOut := runOnce(t, "--init", data)
			if code != exitFailure {
				t.Errorf("exit = %d, want %d", code, exitFailure)
			}
			if !strings.Contains(errOut, "unsafe trash directory") {
				t.Errorf("stderr = %q, want the FR-26 refusal", errOut)
			}
			// The link is still a link: --init neither followed it nor removed it.
			st, err := lstatPath(uidDir)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
				t.Errorf("the <uid> component is not a symlink any more: %v", st.Mode)
			}
		})
	})
}

// TestCheckTrashRootStatOwnerBranch is the owner branch of FR-26 as a unit: the check
// itself, with a stat the kernel would have written. The e2e form of this case needs a
// second uid inside the namespace, which the gate environment cannot make (see the note
// in TestAC12RefusesUnsafeBasket); the branch stays pinned until stage 4's root-only
// suite carries it end to end, and the wiring around it — openTrashDirs reaching this
// check and refusing through it — is proven by the mode and symlink cases that run.
func TestCheckTrashRootStatOwnerBranch(t *testing.T) {
	const dir = syscall.S_IFDIR
	mine := syscall.Stat_t{Mode: dir | 0o1777, Uid: uint32(os.Getuid())}
	if err := checkTrashRootStat("/x/.trash", mine, os.Getuid()); err != nil {
		t.Errorf("a basket we own is refused: %v", err)
	}
	rootOwned := syscall.Stat_t{Mode: dir | 0o1777, Uid: 0}
	if err := checkTrashRootStat("/x/.trash", rootOwned, os.Getuid()); err != nil {
		t.Errorf("a root-owned basket is refused: %v", err)
	}
	other := syscall.Stat_t{Mode: dir | 0o1777, Uid: 1001}
	err := checkTrashRootStat("/x/.trash", other, os.Getuid())
	if err == nil {
		t.Fatal("a basket owned by uid 1001 is accepted, want the FR-26 refusal")
	}
	if !strings.Contains(err.Error(), "unsafe trash directory") ||
		!strings.Contains(err.Error(), "owner is uid 1001") {
		t.Errorf("error = %q, want the FR-26 message naming the owner", err)
	}
	// The sticky rule still runs on the same stat: world-writable without it is refused
	// whatever the owner is.
	loose := syscall.Stat_t{Mode: dir | 0o777, Uid: 0}
	if err := checkTrashRootStat("/x/.trash", loose, 0); err == nil {
		t.Error("a world-writable basket without the sticky bit is accepted")
	}
}

// TestCheckPerUserStatBranches is FR-26 for `<trash>/<uid>` as a unit, the sibling of the
// root-directory branch above: the check itself, with a stat the kernel would have written.
// The owner half has an e2e form as well — the root-only case of stage 5c in
// rootowner_test.go — but that one cannot run below root, so the branch that decides it is
// pinned here, where the suite and the mutation matrix both see it.
func TestCheckPerUserStatBranches(t *testing.T) {
	const dir, link = syscall.S_IFDIR, syscall.S_IFLNK
	mine := syscall.Stat_t{Mode: dir | perUserMode, Uid: uint32(os.Getuid())}
	for _, tc := range []struct {
		name string
		st   syscall.Stat_t
		want string
	}{
		{name: "ours at 0700", st: mine},
		{
			name: "owned by another uid",
			st:   syscall.Stat_t{Mode: dir | perUserMode, Uid: 1001},
			want: "owner is uid 1001",
		},
		{
			name: "a symbolic link",
			st:   syscall.Stat_t{Mode: link | perUserMode, Uid: uint32(os.Getuid())},
			want: "symbolic link",
		},
		{
			name: "not a directory",
			st:   syscall.Stat_t{Mode: syscall.S_IFREG | perUserMode, Uid: uint32(os.Getuid())},
			want: "not a directory",
		},
		{
			name: "the wrong mode",
			st:   syscall.Stat_t{Mode: dir | 0o750, Uid: uint32(os.Getuid())},
			want: "mode is 750, want 700",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkPerUserStat("/x/.trash/0", tc.st, os.Getuid())
			if tc.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted, want the FR-26 refusal naming %q", tc.want)
			}
			if !strings.Contains(err.Error(), "unsafe trash directory") ||
				!strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want the FR-26 message naming %q", err, tc.want)
			}
		})
	}
}

// TestAC12RefusesNonRoot is the refusal D3-41 puts before the first syscall: the
// unprivileged run of the suite is exactly the run FR-57 excludes, and the refusal must
// leave no basket behind — on a directory the caller owns, mkdirat would succeed and
// create a basket of the wrong owner, which is worse than no basket.
func TestAC12RefusesNonRoot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skipf("this test is about the run --init refuses; the gate runs it unprivileged")
	}
	dir := t.TempDir()
	// The refusal happens before the first syscall, so the mount table is never read on
	// the path this test exercises. It is declared anyway, for the world where the
	// refusal is broken (the M105 mutant): without it --init would resolve the temp
	// directory to the filesystem root — /scratch in the gate — and a broken run would
	// leave a basket at the root of the container instead of inside the fixture that
	// cleans itself up. The table changes nothing the test asserts; it contains the
	// damage of the failure it exists to catch.
	writeMountTable(t, fmt.Sprintf("1 0 8:1 / %s rw,relatime - ext4 /dev/sda1 rw\n",
		escapeMountPath(dir)))
	code, out, errOut := runOnce(t, "--init", "-v", dir)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty: a refusal reports nothing as done", out)
	}
	want := "trash: refusing to init: --init requires root (uid 0)\n"
	if errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if strings.Contains(errOut, "Try 'trash --help'") {
		t.Errorf("stderr = %q, want no try-help line: the refusal is not a usage error", errOut)
	}
	if _, err := lstatPath(filepath.Join(dir, trashDirName)); !os.IsNotExist(err) {
		t.Errorf("the refusal created a basket: %v", err)
	}
}

// TestInitWithoutAPathIsAUsageError is the FR-2c shape of an incomplete line: --init
// names its operands (FR-57), and a --init with none has nothing to prepare.
func TestInitWithoutAPathIsAUsageError(t *testing.T) {
	code, out, errOut := runOnce(t, "--init")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "option --init requires a path") {
		t.Errorf("stderr = %q, want the FR-2c shape", errOut)
	}
	if !strings.Contains(errOut, "Try 'trash --help'") {
		t.Errorf("stderr = %q, want the try-help line of a usage error", errOut)
	}
}

// TestInitOperandEmptyNamesNothing is review finding N-2 of 3e: an empty operand is
// not the working directory. Resolving "" would prepare the filesystem of the cwd,
// which is not what an empty argument asks for; the move path answers it with ENOENT
// before a single open (checks.go), and --init answers the same way.
func TestInitOperandEmptyNamesNothing(t *testing.T) {
	_, err := initOperandRoot("")
	if err == nil {
		t.Fatal("initOperandRoot(\"\") returned no error")
	}
	if want := "cannot init '': No such file or directory"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}
