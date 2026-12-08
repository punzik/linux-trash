package main

import (
	"path/filepath"
	"syscall"
	"testing"
)

// The mode promise of FR-25 has to survive the process umask: mkdir applies it, and
// with a mask of 0777 the created directory holds no permission bit at all.

func TestOpenTrashDirsCreatesTheBasketUnderAStrictUmask(t *testing.T) {
	// 0700 & ~0777 is 0000, so the directory cannot even be opened under the mask. The
	// mode is therefore set by the mkdir itself for exactly this case: judging it after
	// creation refused the directory the run had just made — and left it behind, so
	// every later run found the same mode and refused it again.
	root := t.TempDir()
	old := syscall.Umask(0o777)
	t.Cleanup(func() { syscall.Umask(old) })

	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatalf("openTrashDirs under umask 0777: %v", err)
	}
	defer d.close()
	if mode := mustLstat(t, d.uidPath).Mode & 0o777; mode != perUserMode {
		t.Errorf("%s mode = %o, want %o", d.uidPath, mode, perUserMode)
	}
	if mode := mustLstat(t, d.trashPath).Mode & 0o7777; mode != trashRootMode {
		t.Errorf("%s mode = %o, want %o", d.trashPath, mode, trashRootMode)
	}

	// The basket has to be usable afterwards, not just present: a second run finds it
	// and the mask no longer matters, because nothing is created this time.
	again, err := openTrashDirs(root)
	if err != nil {
		t.Fatalf("second openTrashDirs: %v", err)
	}
	again.close()
}

func TestMkdiratModeExactRestoresTheUmask(t *testing.T) {
	// The wrapper clears the process umask for one syscall, and a mask left cleared
	// would widen every later creation the program makes. A second, bare mkdirat under
	// the same mask is what shows the mask came back: 0777 & ~077 is 0700.
	dir := t.TempDir()
	dirFD, err := openatDir(atFDCWD, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(dirFD)
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })

	if err := mkdiratModeExact(dirFD, "exact", 0o777); err != nil {
		t.Fatal(err)
	}
	if mode := mustLstat(t, filepath.Join(dir, "exact")).Mode & 0o777; mode != 0o777 {
		t.Errorf("the exact directory has mode %o, want 777", mode)
	}
	if err := mkdiratMode(dirFD, "masked", 0o777); err != nil {
		t.Fatal(err)
	}
	if mode := mustLstat(t, filepath.Join(dir, "masked")).Mode & 0o777; mode != 0o700 {
		t.Errorf("a directory made after the wrapper has mode %o, want 700: the umask was not restored", mode)
	}
}
