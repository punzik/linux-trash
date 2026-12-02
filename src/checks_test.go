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

// Tests of the "may this operand be moved at all" checks (FR-5, FR-21..FR-24, FR-29).
// Each check gets its own case, and the cases that can be reached at the same time get
// a case of their own, because the order of the checks decides which message the user
// reads (docs/stage1.md, substage 1c1).

// newView reads the table the environment points at, which is the real one unless a
// test replaced it.
func newView(t *testing.T) *fsView {
	t.Helper()
	return newFSView()
}

// wantRefusal asserts the operand was refused with exactly this message.
func wantRefusal(t *testing.T, ref operandRef, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the operand was accepted: %+v", ref)
	}
	if got := err.Error(); got != want {
		t.Errorf("error =\n%s\nwant\n%s", got, want)
	}
	if ref.dirFD >= 0 {
		t.Errorf("a refused operand must not leave an open descriptor (dirFD = %d)", ref.dirFD)
	}
}

func TestCheckOperandRefusesDotAndDotdot(t *testing.T) {
	dir := t.TempDir()
	view := newView(t)
	for _, arg := range []string{".", "..", "./", "./.", dir, dir + "/.", dir + "/..", dir + "/./", dir + "/../"} {
		want := "refusing to remove '.' or '..' directory: skipping " + quoteName(arg)
		if arg == dir {
			// The temporary directory itself is not a "." component; only its
			// spelled-out forms are.
			continue
		}
		_, err := checkOperand(arg, view, checkPolicy{})
		if err == nil {
			t.Errorf("%q was accepted", arg)
			continue
		}
		var oe *operandError
		if !errors.As(err, &oe) || oe.kind != refusalDots {
			t.Errorf("%q: error = %v, want the FR-5 refusal", arg, err)
		}
		if got := err.Error(); got != want {
			t.Errorf("%q: error = %s, want %s", arg, got, want)
		}
	}
}

// TestCheckOperandDotComponentIsRefusedEvenWhenItIsARealDirectory is the AC-4 case
// that the corpus answers differently: rm reports "Is a directory" for `dir/.`,
// because it asks the kernel, while FR-5 refuses the *spelling* before looking.
func TestCheckOperandDotComponentIsRefusedEvenWhenItIsARealDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := checkOperand(filepath.Join(dir, "sub")+"/.", newView(t), checkPolicy{})
	var oe *operandError
	if !errors.As(err, &oe) || oe.kind != refusalDots {
		t.Fatalf("error = %v, want the FR-5 refusal", err)
	}
}

func TestCheckOperandMissingOperand(t *testing.T) {
	dir := t.TempDir()
	_, err := checkOperand(filepath.Join(dir, "absent"), newView(t), checkPolicy{})
	var oe *operandError
	if !errors.As(err, &oe) {
		t.Fatalf("error = %v, want an operand error", err)
	}
	if !errors.Is(err, syscall.ENOENT) {
		t.Errorf("error = %v, want it to unwrap to ENOENT", err)
	}
	if !oe.missing {
		t.Error("a missing operand must be flagged as missing, or -f cannot recognise it")
	}
	if !oe.hiddenByForce() {
		t.Error("ENOENT must be hidden by -f (FR-8)")
	}
	want := "cannot move " + quoteName(filepath.Join(dir, "absent")) + ": No such file or directory"
	if err.Error() != want {
		t.Errorf("error = %s, want %s", err, want)
	}
}

// TestCheckOperandTrailingSlashAndDanglingSymlink pins the two spellings whose last
// component the engine must not resolve: `d/` names d, and a dangling symlink is still
// an object that can be moved (FR-33).
func TestCheckOperandTrailingSlashAndDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), link); err != nil {
		t.Fatal(err)
	}

	ref, err := checkOperand(sub+"/", newView(t), checkPolicy{})
	if err != nil {
		t.Fatalf("d/: %v", err)
	}
	if ref.name != "sub" {
		t.Errorf("name = %q, want sub", ref.name)
	}
	if ref.path != filepath.Join(dir, "sub") {
		t.Errorf("path = %q, want the directory itself", ref.path)
	}
	ref.close()

	ref, err = checkOperand(link, newView(t), checkPolicy{})
	if err != nil {
		t.Fatalf("dangling symlink: %v", err)
	}
	defer ref.close()
	if ref.st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
		t.Errorf("mode = %o, want a symlink: the engine moves the link, not its target", ref.st.Mode)
	}
}

// TestCheckOperandDirFDIsTheContainingDirectory is the NFR-3 property the whole
// descriptor scheme rests on: the object is checked and moved through the same
// descriptor, and it is the directory the *resolved* path says.
func TestCheckOperandDirFDIsTheContainingDirectory(t *testing.T) {
	real := t.TempDir()
	wrapper := t.TempDir()
	link := filepath.Join(wrapper, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(link, "f")
	if err := os.WriteFile(filepath.Join(real, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	ref, err := checkOperand(name, newView(t), checkPolicy{})
	if err != nil {
		t.Fatalf("checkOperand: %v", err)
	}
	defer ref.close()
	if ref.dir != cleanMountPath(real) {
		t.Errorf("dir = %q, want the resolved %q", ref.dir, cleanMountPath(real))
	}
	st, err := fstatFD(ref.dirFD)
	if err != nil {
		t.Fatal(err)
	}
	dirSt, err := lstatPath(real)
	if err != nil {
		t.Fatal(err)
	}
	if st.Dev != dirSt.Dev || st.Ino != dirSt.Ino {
		t.Error("dirFD is not the containing directory of the resolved path")
	}
	if ref.st.Dev != st.Dev {
		t.Error("the object and its directory are on devices that disagree; FR-21 would fire next")
	}
}

// TestCheckOperandRefusesCrossDeviceRoot is FR-21 measured against a table that lies
// about the device under a mount point: the object's own st_dev is the truth, and a
// basket on the device the table names would be a basket on another filesystem.
func TestCheckOperandRefusesCrossDeviceRoot(t *testing.T) {
	tmp := "/tmp"
	if _, err := lstatPath(tmp); err != nil {
		t.Skip("/tmp is not there")
	}
	real, err := fsRootOf(tmp)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A table whose only entry covers everything on a device no object is on.
	writeMountTable(t, "1 0 8:99 / / rw,relatime - ext4 /dev/sda1 rw\n")
	_, err = checkOperand(f, newView(t), checkPolicy{})
	if err == nil || !strings.Contains(err.Error(), "cross-device trash destination") {
		t.Fatalf("error = %v, want the FR-21 refusal (the real root was %s on %x)", err, real.root, real.dev)
	}
	if !strings.Contains(err.Error(), "cannot move") {
		t.Errorf("error = %s, want the cannot-move shape", err)
	}
}

// TestCheckOperandRefusesPseudoFilesystems is AC-9 for the checks: the real /proc and
// /sys, by mount-table name and, with no table at all, by statfs f_type.
func TestCheckOperandRefusesPseudoFilesystems(t *testing.T) {
	for _, path := range []string{"/proc/self", "/sys/kernel", "/proc/self/environ"} {
		if _, err := lstatPath(path); err != nil {
			t.Skipf("%s: %v", path, err)
		}
		_, err := checkOperand(path, newView(t), checkPolicy{})
		if err == nil || !strings.Contains(err.Error(), "pseudo filesystem '") {
			t.Errorf("%s: error = %v, want the FR-22 refusal", path, err)
		}
	}
}

func TestCheckOperandPseudoFSWithoutMountinfo(t *testing.T) {
	if _, err := lstatPath("/proc/self"); err != nil {
		t.Skip("no /proc")
	}
	// The table is unusable, so FR-20 walks up by st_dev and FR-22 has to fall back
	// to statfs f_type: the branch where a devtmpfs-style filesystem is *not*
	// distinguishable is FR-22's documented limitation, and proc still is.
	t.Setenv("TRASH_MOUNTINFO", filepath.Join(t.TempDir(), "absent"))
	_, err := checkOperand("/proc/self/environ", newView(t), checkPolicy{})
	if err == nil || !strings.Contains(err.Error(), "pseudo filesystem ") {
		t.Fatalf("error = %v, want the FR-22 refusal from statfs", err)
	}
}

// TestCheckOperandRefusesFileSystemRoot is FR-23: an operand that is the root of its
// own filesystem, recognized by device and inode rather than by path text.
func TestCheckOperandRefusesFileSystemRoot(t *testing.T) {
	for _, path := range []string{"/tmp", "/"} {
		root, err := fsRootOf(path)
		if err != nil {
			t.Fatal(err)
		}
		if root.root != path {
			continue // not a mount point on this machine; nothing to check here
		}
		_, err = checkOperand(path, newView(t), checkPolicy{})
		if err == nil || !strings.Contains(err.Error(), "filesystem root") {
			t.Errorf("%s: error = %v, want the FR-23 refusal", path, err)
		}
	}
}

// TestCheckOperandPseudoFSBeforeFileSystemRoot pins the order: /proc is both a mount
// point and a pseudo-filesystem, and the answer that explains the situation is the
// filesystem, not the root.
func TestCheckOperandPseudoFSBeforeFileSystemRoot(t *testing.T) {
	if _, err := lstatPath("/proc"); err != nil {
		t.Skip("no /proc")
	}
	_, err := checkOperand("/proc", newView(t), checkPolicy{})
	if !strings.Contains(err.Error(), "pseudo filesystem 'proc'") {
		t.Errorf("error = %v, want FR-22 before FR-23", err)
	}
}

// TestCheckOperandRefusesOperandsInATrashDirectory is FR-24, three ways in.
func TestCheckOperandRefusesOperandsInATrashDirectory(t *testing.T) {
	root := t.TempDir()
	basket := filepath.Join(root, trashDirName, "1000")
	if err := os.MkdirAll(basket, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(basket, "251127094112-f")
	if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory that reaches the basket through a symlink component: the directory
	// part is resolved, so the resolved path is inside the basket.
	wrapper := t.TempDir()
	if err := os.Symlink(filepath.Join(root, trashDirName), filepath.Join(wrapper, "bin")); err != nil {
		t.Fatal(err)
	}

	cases := []string{
		filepath.Join(root, trashDirName),
		victim,
		filepath.Join(wrapper, "bin", "1000", "251127094112-f"),
	}
	for _, arg := range cases {
		ref, err := checkOperand(arg, newView(t), checkPolicy{})
		wantRefusal(t, ref, err, "cannot move "+quoteName(arg)+": already in a trash directory")
	}
}

// TestCheckOperandMountedSubtree is FR-29 with a synthetic table: refusal by default,
// the list reported when the user accepts it, and the FR-15 wording when the option
// that got there was --one-file-system.
func TestCheckOperandMountedSubtree(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "t"), 0o700); err != nil {
		t.Fatal(err)
	}
	operand := filepath.Join(dir, "t")
	// The covering entry has to name the device the operand really is on, or FR-21
	// refuses it before FR-29 is reached: the table below is synthetic only in the
	// mounts it puts inside the operand.
	real, err := fsRootOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("1 0 %s / / rw,relatime - ext4 /dev/sda1 rw\n", devString(real.dev)) +
		"2 1 8:2 / " + operand + "/m rw,relatime - xfs /dev/sdb1 rw\n" +
		"3 1 8:3 / " + operand + "/m/deeper rw,relatime - btrfs /dev/sdc1 rw\n"
	writeMountTable(t, table)
	view := newView(t)

	_, err = checkOperand(operand, view, checkPolicy{})
	want := "cannot move " + quoteName(operand) + ": contains mounted directory " +
		quoteName(operand+"/m") + " (use --allow-mounted-subtrees)"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v,\nwant  %s", err, want)
	}

	// With the option the operand is accepted and the mounts come back for the
	// warning the engine prints (FR-29).
	ref, err := checkOperand(operand, view, checkPolicy{allowMounted: true})
	if err != nil {
		t.Fatalf("with --allow-mounted-subtrees: %v", err)
	}
	defer ref.close()
	if len(ref.travels) != 2 {
		t.Errorf("travels = %v, want both mounts inside", ref.travels)
	}

	_, err = checkOperand(operand, view, checkPolicy{oneFileSystem: true})
	if err == nil || !strings.HasSuffix(err.Error(), "(implied by --one-file-system)") {
		t.Errorf("error = %v, want the FR-15 note", err)
	}
}

// TestCheckOperandMountsAreNotGuessedWithoutATable is the documented limitation: a
// table that cannot be read is not the same as a table with nothing inside, and the
// check must not invent a refusal.
func TestCheckOperandMountsAreNotGuessedWithoutATable(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRASH_MOUNTINFO", filepath.Join(t.TempDir(), "absent"))
	ref, err := checkOperand(f, newView(t), checkPolicy{})
	if err != nil {
		t.Fatalf("error = %v, want the operand accepted without a table", err)
	}
	defer ref.close()
	if ref.root.source != rootFromDevice {
		t.Errorf("root came from %v, want the st_dev fallback", ref.root.source)
	}
}
