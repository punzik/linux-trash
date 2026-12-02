package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The --preserve-root=all half of FR-4: the mount-point refusal, the directory-only guard,
// the order against FR-22, and the case that separates the parent from the grandparent.
// The '/' failsafe half lives in root_test.go; these two share runRemovedStrings.
// mountPointOperand returns a directory on this machine whose device differs from the
// device of the directory above it — a mount point, which is what --preserve-root=all is
// about. Candidates are checked rather than trusted, and the test skips when the machine
// has none of them: the point of the check is the device change, not the name.
//
// The candidates are mount points of a filesystem that FR-22 does not refuse, so nothing
// earlier answers for them. /dev/pts is devpts, which is outside the closed list of
// pseudo-filesystems precisely because it holds the terminals of the running system.
func mountPointOperand(t *testing.T) string {
	t.Helper()
	for _, cand := range []string{"/dev/pts", "/tmp"} {
		st, err := lstatPath(cand)
		if err != nil {
			continue
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			continue
		}
		// The same split the checks use, so "the directory above it" means the directory
		// the checks would hold open while they look.
		parent, _ := splitOperand(cand)
		parentSt, err := lstatPath(parent)
		if err != nil {
			continue
		}
		if st.Dev != parentSt.Dev {
			return cand
		}
	}
	t.Skip("no mount point among the candidates of this test")
	return ""
}

func TestPreserveRootAllRefusesAMountPoint(t *testing.T) {
	operand := mountPointOperand(t)

	// Why a mount point may be named here at all: the operand is refused before any rename,
	// and not by the check under test — a mount point is the root of its own filesystem, so
	// FR-23 refuses it even if the =all check below were removed entirely. That is the
	// property the sibling case asserts (`trash -r <operand>` gives `filesystem root`), so a
	// wrong answer here can only be a wrong line, which is what the test is looking at.
	code, out, errOut := runRemovedStrings([]string{"--preserve-root=all", "-r", operand}, "")
	want := "trash: skipping " + quoteName(operand) + ", since it's on a different device\n" +
		"trash: and --preserve-root=all is in effect\n"
	if errOut != want {
		t.Errorf("stderr =\n%s\nwant:\n%s", errOut, want)
	}
	if code != exitFailure {
		t.Errorf("exit = %d, want %d (rm returns RM_ERROR from this branch, measured)", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing", out)
	}
	// The operand is where it was: the refusal is the whole answer.
	if _, err := lstatPath(operand); err != nil {
		t.Errorf("%s must be untouched: %v", operand, err)
	}
}

// TestPreserveRootAllNeedsRecursiveAndADirectory pins the two shapes in which the option
// says nothing at all, both of them measured against rm 9.11: a directory operand without
// -r gets the directory error, and a file operand is not looked at for devices.
func TestPreserveRootAllNeedsRecursiveAndADirectory(t *testing.T) {
	operand := mountPointOperand(t)

	_, _, errOut := runRemovedStrings([]string{"--preserve-root=all", operand}, "")
	if strings.Contains(errOut, "--preserve-root=all is in effect") {
		t.Errorf("without -r the option must stay silent, stderr was %q", errOut)
	}
	// The answer here is FR-23's, not rm's `Is a directory`: a mount point is a filesystem
	// root, the operand checks answer before the directory rule of FR-9, and X-26 already
	// records that difference. What this test owns is only that =all says nothing without -r.

	dir := t.TempDir()
	file := dir + "/f"
	if err := os.WriteFile(file, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref, err := checkOperand(file, newFSView(), checkPolicy{recursive: true, preserveAll: true})
	if err != nil {
		t.Errorf("a file is not a mount point for this check: %v", err)
	}
	ref.close()
}

// TestPreserveRootAllFollowsTheOperandNotItsMountTableRow: the check compares the operand
// with the directory above it, so an ordinary directory of a scratch tree passes it even
// when the filesystem it lives on is a mount point one level up. This is the difference
// from FR-29, which looks at the mounts *inside* the operand.
func TestPreserveRootAllPassesAnOrdinaryDirectory(t *testing.T) {
	dir := t.TempDir()
	ref, err := checkOperand(dir, newFSView(), checkPolicy{recursive: true, preserveAll: true})
	if err != nil {
		t.Fatalf("a directory on the device of its parent must pass: %v", err)
	}
	ref.close()
}

// TestPseudoFilesystemAnswersBeforePreserveAll pins the order the plan of 2.4 did not
// state and 2d decided: FR-22 first, then the two FR-4 protections. The order is ours —
// rm has no notion of a pseudo-filesystem — so it is the code comment in root.go and this
// test that hold it, and without the test a mutation that moves =all in front of FR-22
// stays green (mutation m9 of the 2d review).
func TestPseudoFilesystemAnswersBeforePreserveAll(t *testing.T) {
	_, _, errOut := runRemovedStrings([]string{"--preserve-root=all", "-r", "/proc"}, "")
	if !strings.Contains(errOut, "pseudo filesystem 'proc' is not supported") {
		t.Errorf("stderr = %q, want the FR-22 refusal", errOut)
	}
	if strings.Contains(errOut, "--preserve-root=all is in effect") {
		t.Errorf("stderr = %q, want no =all line before the filesystem answer", errOut)
	}
}

// mountPointFile returns a file whose device differs from the device of the directory
// above it — a file that is itself a mount point. The guard that only directories are
// checked has no other way to show itself: a file inside a mount point shares its
// parent's device, so it passes the comparison with or without the guard (mutation m13).
func mountPointFile(t *testing.T) string {
	t.Helper()
	for _, cand := range []string{"/etc/hosts", "/etc/resolv.conf"} {
		st, err := lstatPath(cand)
		if err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
			continue
		}
		parent, _ := splitOperand(cand)
		parentSt, err := lstatPath(parent)
		if err != nil {
			continue
		}
		if st.Dev != parentSt.Dev {
			return cand
		}
	}
	t.Skip("no file is its own mount point on this machine")
	return ""
}

func TestPreserveRootAllLooksAtDirectoriesOnly(t *testing.T) {
	operand := mountPointFile(t)

	ref, err := checkOperand(operand, newFSView(), checkPolicy{recursive: true, preserveAll: true})
	if err != nil {
		t.Errorf("%s: %v, want no =all refusal for a file", operand, err)
	}
	ref.close()
}

// TestForceDoesNotHideTheRootRefusals is the FR-8 boundary for the two new refusals: they
// are not answers about a missing object, so -f hides nothing (mutation m14: routing the
// pair through the -f rule would make `trash -f -r /` a silent success).
func TestForceDoesNotHideTheRootRefusals(t *testing.T) {
	for _, argv := range [][]string{
		{"-f", "-r", "/"},
		{"-f", "--no-preserve-root", "-r", "/"},
	} {
		code, _, errOut := runRemovedStrings(argv, "")
		if code != exitFailure {
			t.Errorf("%v: exit = %d, want %d", argv, code, exitFailure)
		}
		want := "trash: it is dangerous to operate recursively on '/'\n" +
			"trash: use --no-preserve-root to override this failsafe\n"
		if argv[1] == "--no-preserve-root" {
			want = "trash: cannot move '/': filesystem root\n"
		}
		if errOut != want {
			t.Errorf("%v: stderr = %q, want %q", argv, errOut, want)
		}
	}

	operand := mountPointOperand(t)
	code, _, errOut := runRemovedStrings([]string{"-f", "--preserve-root=all", "-r", operand}, "")
	if code != exitFailure || !strings.Contains(errOut, "--preserve-root=all is in effect") {
		t.Errorf("-f must not hide the =all refusal: exit %d, stderr %q", code, errOut)
	}
}

// writableMountPoint returns a mount point the test may create a directory in. /tmp on
// this machine is one (dev 111, its parent `/` is dev 110); on a machine where no
// candidate is both a mount point and writable the test that needs it is skipped rather
// than quietly checking nothing.
func writableMountPoint(t *testing.T) string {
	t.Helper()
	for _, cand := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		st, err := lstatPath(cand)
		if err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			continue
		}
		parent, _ := splitOperand(cand)
		parentSt, err := lstatPath(parent)
		if err != nil || st.Dev == parentSt.Dev {
			continue // not a mount point
		}
		if faccessWritable(atFDCWD, cand) != nil {
			continue // not writable: the test would not be about a directory inside it
		}
		return cand
	}
	t.Skip("no writable mount point among the candidates of this test")
	return ""
}

// TestPreserveRootAllLooksInsideAMountPointComparesTheParent is the case that separates
// "the operand and the directory above it" from "the operand and the directory above that
// one": a fresh directory directly inside a mount point has its parent's device and a
// parent whose own parent is on another one. The first version of the check stepped to
// `..` from the containing directory and so refused every operand one level inside a
// mount point — round 2 of the 2d review, blocker finding 1, reproduced with
// `trash --preserve-root=all -r /tmp/<dir>` against `rm`, which removes the same operand
// without a word (measured: docs/stage2.md, the 2d measurements (§6), case 11).
func TestPreserveRootAllLooksInsideAMountPointComparesTheParent(t *testing.T) {
	mount := writableMountPoint(t)

	dir, err := os.MkdirTemp(mount, "trash-ac2d-")
	if err != nil {
		t.Skipf("cannot create a directory inside %s: %v", mount, err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	ref, err := checkOperand(dir, newFSView(), checkPolicy{recursive: true, preserveAll: true})
	if err != nil {
		t.Errorf("%s: %v, want no =all refusal: its parent is on the same device", dir, err)
	}
	ref.close()
}

// TestRecursiveRefusalOfASectionRootIsTheSharedLine is the run-level sibling of the =all
// case above and the case AC-7 names without any =all in the argv: a directory that is
// the root of its own filesystem, recursed into, is refused with the line of FR-23. It
// belongs with the mount point cases because it is the only run-level case where naming a
// real mount point is safe by another check: FR-23 refuses the operand before the move
// loop opens a basket, so no object is touched whichever way the check under test answers.
func TestRecursiveRefusalOfASectionRootIsTheSharedLine(t *testing.T) {
	operand := mountPointOperand(t)

	code, _, errOut := runRemovedStrings([]string{"-r", operand}, "")
	if code != exitFailure {
		t.Errorf("%s: exit = %d, want %d", operand, code, exitFailure)
	}
	if want := "trash: cannot move " + quoteName(operand) + ": filesystem root\n"; errOut != want {
		t.Errorf("%s: stderr = %q, want %q", operand, errOut, want)
	}
}
