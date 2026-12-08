package main

// AC-12's owner half, end to end, under root (stage 5c of dev/stage5.md).
//
// FR-26 refuses a basket whose owner is neither root nor the caller, and a `<uid>`
// directory that is not the caller's own. The branches themselves are decided by unit tests
// on a stat the kernel would have written (TestCheckTrashRootStatOwnerBranch and
// TestCheckPerUserStatBranches); the end-to-end form needs a second uid to own the
// directory, and only a real root can make one. Inside `unshare -m -r` the only mapped uid
// is the caller's and chown to an unmapped uid answers EINVAL — the measurement recorded in
// src/init_test.go where the case was deferred out of stage 3/4 — so this test skips outside
// root, and the gate's `root` step runs it as uid 0.
//
// The fixture is a directory of the caller's own under a filesystem root, because the
// basket of AC-12 sits at `<root>/.trash`: the root comes from diskRootCandidates
// (TRASH_TEST_DISK_ROOT, then TMPDIR, /tmp, /var/tmp, /dev/shm), so nothing is written
// outside the disposable area,
// and every case names its own basket through TRASH_DIRNAME (§6) and removes it on the way
// out.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// otherOwnerUID is the second user of these fixtures: a uid that is not root and not this
// process. It does not have to exist on the machine — chown(2) takes a number, and the
// point of the case is precisely that the owner is somebody nobody here is.
const otherOwnerUID = 1000

// basketRootForOwnerTest picks a writable filesystem root, which is the directory whose
// `.trash` is at stake. A directory that merely sits on some filesystem is not enough: the
// basket would be built at the ancestor's root, outside the fixture that cleans itself up.
func basketRootForOwnerTest(t *testing.T) string {
	t.Helper()
	for _, cand := range diskRootCandidates() {
		dev, err := statDev(cand)
		if err != nil {
			t.Logf("AC-12: %s is not on this machine (%v)", cand, err)
			continue
		}
		parentDev, err := statDev(filepath.Dir(cand))
		if err != nil || parentDev == dev {
			t.Logf("AC-12: %s is not a filesystem root here", cand)
			continue
		}
		probe, err := os.CreateTemp(cand, ".trash-ac12-probe-")
		if err != nil {
			t.Logf("AC-12: %s is not writable (%v)", cand, err)
			continue
		}
		name := probe.Name()
		probe.Close()
		os.Remove(name)
		return cand
	}
	// Not a skip: the root step exists to run this case, and a machine with no writable
	// filesystem root among the disposable candidates has nowhere for root to put a basket
	// without leaving the sandbox.
	t.Fatalf("no writable filesystem root among %v", diskRootCandidates())
	return ""
}

func TestAC12RefusesABasketOfAnotherOwner(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skipf("a basket of a second owner needs root to make one: this run is uid %d", os.Getuid())
	}
	root := basketRootForOwnerTest(t)
	serial := 0
	// mkFixture gives one case a basket name of its own and a data directory to move from.
	// Two cases sharing a basket would answer each other's questions: the second would find
	// what the first built, and neither would be testing its own setup.
	mkFixture := func(t *testing.T) (data, basket string) {
		t.Helper()
		serial++
		// The prefix is the one the gate's hygiene check looks for ("/trash-ac"): a leftover of
		// this test has to be visible to the check that exists to see leftovers.
		name := fmt.Sprintf("trash-ac12-%d-%d", os.Getpid(), serial)
		t.Setenv(trashDirNameVar, name)
		basket = filepath.Join(root, name)
		data = filepath.Join(root, "trash-ac12-data-"+strconv.Itoa(serial))
		if err := os.Mkdir(data, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(basket); err != nil {
				t.Logf("cleanup %s: %v", basket, err)
			}
			if err := os.RemoveAll(data); err != nil {
				t.Logf("cleanup %s: %v", data, err)
			}
		})
		return data, basket
	}
	makeBasket := func(t *testing.T, basket string) {
		t.Helper()
		if err := os.Mkdir(basket, 0o700); err != nil {
			t.Fatal(err)
		}
		// os.ModeSticky, not 0o1000: a FileMode's permission bits are the low nine, and 0o1777
		// would quietly give a basket that is world-writable without the sticky bit.
		if err := os.Chmod(basket, os.ModeSticky|0o777); err != nil {
			t.Fatal(err)
		}
	}
	// wantUnsafe is the FR-26 message, which is fixed text plus the failing fact. --init reports
	// it through reportError, which closes with the try-help line; the move path prints one line
	// per operand (FR-6) and does not. This test is about the refusal, so it pins both shapes as
	// the product states them rather than asking FR-26 for a reporting rule it does not have.
	wantUnsafe := func(path, reason string) string {
		return "trash: unsafe trash directory " + quoteName(path) +
			": unexpected owner or mode (" + reason + ")\n"
	}
	// checkInitReport compares stderr against the FR-26 line and, separately, against the
	// closing line reportError adds — so a change to the reporting layer names itself instead
	// of reading as an ownership regression.
	checkInitReport := func(t *testing.T, got, want string) {
		t.Helper()
		wantFull := want + tryHelp + "\n"
		if got == wantFull {
			return
		}
		if first, rest, _ := strings.Cut(got, "\n"); first+"\n" != want {
			t.Errorf("stderr = %q, want the FR-26 line %q", got, want)
		} else if rest+"\n" != tryHelp+"\n" {
			t.Errorf("stderr tail = %q, want the try-help line %q", rest, tryHelp)
		}
	}
	// chownTo states the fact the case is built on: a chown that silently did nothing would
	// let every case below pass for the wrong reason, because the owner would still be root.
	chownTo := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Chown(path, otherOwnerUID, otherOwnerUID); err != nil {
			t.Fatalf("chown %s to %d: %v", path, otherOwnerUID, err)
		}
		st, err := lstatPath(path)
		if err != nil {
			t.Fatal(err)
		}
		if int(st.Uid) != otherOwnerUID {
			t.Fatalf("the fixture owner is %d after chown to %d: the case would prove nothing",
				st.Uid, otherOwnerUID)
		}
	}
	writeFile := func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("payload\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("--init makes the basket AC-12 names, as real root", func(t *testing.T) {
		// The first line of AC-12 under the uid the root step really is: `<root>/.trash` at
		// 1777 root:root and `<uid>` at 0700, both created and both reported. The suite's case
		// makes the same basket through `unshare -m -r`, where root is mapped; here nothing is
		// mapped and the owner the kernel records is the one FR-25 names.
		data, basket := mkFixture(t)
		code, out, errOut := runOnce(t, "--init", "-v", data)
		if code != exitOK {
			t.Fatalf("exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		own := filepath.Join(basket, strconv.Itoa(os.Getuid()))
		want := "created " + quoteName(basket) + "\ncreated " + quoteName(own) + "\n"
		if out != want {
			t.Errorf("stdout = %q, want %q", out, want)
		}
		for _, c := range []struct {
			path string
			mode uint32
		}{
			{basket, trashRootMode},
			{own, perUserMode},
		} {
			st, err := lstatPath(c.path)
			if err != nil {
				t.Fatalf("%s: %v", c.path, err)
			}
			if st.Mode&0o7777 != c.mode || st.Uid != 0 {
				t.Errorf("%s is %04o owned by uid %d, want %04o owned by uid 0",
					c.path, st.Mode&0o7777, st.Uid, c.mode)
			}
		}
		// The group is FR-25's for the shared directory only ("mode 1777, владелец root");
		// `<uid>` gets whatever group its creator's filesystem gives it, and asserting 0 there
		// would fail a correct build on a mounted filesystem with a group mapping.
		if st, err := lstatPath(basket); err != nil {
			t.Fatal(err)
		} else if st.Gid != 0 {
			t.Errorf("%s group = %d, want 0: AC-12 names root:root for the shared directory",
				basket, st.Gid)
		}
	})

	t.Run("--init on a basket owned by another uid", func(t *testing.T) {
		data, basket := mkFixture(t)
		makeBasket(t, basket)
		chownTo(t, basket)
		code, out, errOut := runOnce(t, "--init", "-v", data)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty: a refusal reports nothing as done", out)
		}
		checkInitReport(t, errOut, wantUnsafe(basket, "owner is uid "+strconv.Itoa(otherOwnerUID)))
		// The refusal leaves the basket as it is: --init is not the owner that could fix it,
		// and it is not the one that may trust it either (FR-26).
		st, err := lstatPath(basket)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode&0o7777 != 0o1777 || int(st.Uid) != otherOwnerUID {
			t.Errorf("the basket became %04o owned by %d, want it left at 1777 owned by %d",
				st.Mode&0o7777, st.Uid, otherOwnerUID)
		}
		if _, err := lstatPath(filepath.Join(basket, strconv.Itoa(os.Getuid()))); !os.IsNotExist(err) {
			t.Errorf("the refusal created a <uid> directory: %v", err)
		}
	})

	t.Run("a move into a basket owned by another uid", func(t *testing.T) {
		data, basket := mkFixture(t)
		makeBasket(t, basket)
		chownTo(t, basket)
		file := filepath.Join(data, "note.txt")
		writeFile(t, file)
		code, out, errOut := runOnce(t, file)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty", out)
		}
		if want := wantUnsafe(basket, "owner is uid "+strconv.Itoa(otherOwnerUID)); errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
		// The object is untouched, byte for byte: FR-26 refuses before the move, and a refusal
		// that had already moved something would be the failure this test exists to catch.
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("the object was moved away: %v", err)
		}
		if string(got) != "payload\n" {
			t.Errorf("the object changed: %q", got)
		}
	})

	t.Run("<uid> directory owned by another uid", func(t *testing.T) {
		data, basket := mkFixture(t)
		makeBasket(t, basket)
		uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))
		if err := os.Mkdir(uidDir, 0o700); err != nil {
			t.Fatal(err)
		}
		chownTo(t, uidDir)
		want := wantUnsafe(uidDir, "owner is uid "+strconv.Itoa(otherOwnerUID))

		code, out, errOut := runOnce(t, "--init", "-v", data)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty", out)
		}
		checkInitReport(t, errOut, want)
		// The directory of another user is not a basket of ours either: a move refuses on the
		// same check, and the object stays where it was.
		file := filepath.Join(data, "note.txt")
		writeFile(t, file)
		code, _, errOut = runOnce(t, file)
		if code != exitFailure || errOut != want {
			t.Errorf("move: exit %d, stderr %q; want %d, %q", code, errOut, exitFailure, want)
		}
		if _, err := lstatPath(file); err != nil {
			t.Errorf("the object was moved into a refused basket: %v", err)
		}
	})

	t.Run("the caller's uid, not the directory's owner", func(t *testing.T) {
		// The shape of a shared /tmp: a basket of root's, another user's directory already in
		// it, and this run as root from a directory that belongs to that other user. FR-25 says
		// the `<uid>` directory is the caller's; the owner of the operand's directory says
		// nothing about who is running.
		data, basket := mkFixture(t)
		makeBasket(t, basket)
		foreign := filepath.Join(basket, strconv.Itoa(otherOwnerUID))
		if err := os.Mkdir(foreign, 0o700); err != nil {
			t.Fatal(err)
		}
		chownTo(t, foreign)
		chownTo(t, data)

		code, out, errOut := runOnce(t, "--init", "-v", data)
		if code != exitOK {
			t.Fatalf("exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		own := filepath.Join(basket, strconv.Itoa(os.Getuid()))
		if want := "created " + quoteName(own) + "\n"; out != want {
			t.Errorf("stdout = %q, want %q: only the caller's own directory was missing", out, want)
		}
		st, err := lstatPath(own)
		if err != nil {
			t.Fatalf("the caller's <uid> directory was not created: %v", err)
		}
		if st.Mode&0o777 != perUserMode || int(st.Uid) != os.Getuid() {
			t.Errorf("<uid> is %04o owned by %d, want %04o owned by %d",
				st.Mode&0o777, st.Uid, perUserMode, os.Getuid())
		}
		// The other user's directory is untouched, journal and all: it is theirs, and nobody
		// here writes into it.
		if got := movedNames(t, foreign); len(got) != 0 {
			t.Errorf("%s holds %v, want it untouched", foreign, got)
		}
		if _, err := lstatPath(filepath.Join(foreign, indexName)); !os.IsNotExist(err) {
			t.Errorf("the journal of another user was created: %v", err)
		}

		// And a real move lands in the caller's directory, not in the other user's: the same
		// FR-25/FR-26 pair, seen from the far side of the checks.
		file := filepath.Join(data, "note.txt")
		writeFile(t, file)
		code, _, errOut = runOnce(t, file)
		if code != exitOK {
			t.Fatalf("move exit = %d, want %d (stderr %q)", code, exitOK, errOut)
		}
		if _, err := lstatPath(file); !os.IsNotExist(err) {
			t.Errorf("the object was not moved: %v", err)
		}
		if got := movedNames(t, own); len(got) != 1 || !strings.HasSuffix(got[0], "-note.txt") {
			t.Errorf("our basket holds %v, want one entry named ...-note.txt", got)
		}
		if got := movedNames(t, foreign); len(got) != 0 {
			t.Errorf("%s holds %v, want it untouched", foreign, got)
		}
	})
}
