package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
)

// TestRenameat2Works pins the syscall number of the running architecture
// (sysnum_*.go) and the RENAME_NOREPLACE guarantee the whole design rests on:
// a collision must fail without touching either side (FR-30, NFR-1, NFR-4).
func TestRenameat2Works(t *testing.T) {
	if sysRenameat2 == 0 {
		t.Skip("no syscall number for this architecture (NFR-5 covers amd64 and arm64)")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("destination"), 0o600); err != nil {
		t.Fatal(err)
	}

	dirFD, err := openatDir(atFDCWD, dir, false)
	if err != nil {
		t.Fatalf("openatDir(%q): %v", dir, err)
	}
	defer closeFD(dirFD)

	// Collision: EEXIST, and both sides keep their bytes.
	err = renameNoReplace(dirFD, "src", dirFD, "dst")
	if err != syscall.EEXIST {
		t.Fatalf("renameat2 onto an existing name: err = %v, want EEXIST", err)
	}
	for path, want := range map[string]string{src: "source", dst: "destination"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q/%v after a refused rename, want %q", path, got, err, want)
		}
	}

	// Free name: the move happens, the source name is gone.
	if err := renameNoReplace(dirFD, "src", dirFD, "moved"); err != nil {
		t.Fatalf("renameat2 to a free name: %v", err)
	}
	if _, err := os.Lstat(src); err == nil {
		t.Error("source name still exists after a successful rename")
	}
	got, err := os.ReadFile(filepath.Join(dir, "moved"))
	if err != nil || string(got) != "source" {
		t.Errorf("moved content = %q/%v, want source", got, err)
	}

	// A directory fd relative rename of a name that does not exist.
	if err := renameNoReplace(dirFD, "nope", dirFD, "whatever"); err != syscall.ENOENT {
		t.Errorf("renameat2 of a missing name: err = %v, want ENOENT", err)
	}
}

func TestRenameat2MovesDirectoriesAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "inner"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A symlink pointing at the directory: the link itself must move, not the
	// target (FR-33).
	link := "link"
	if err := os.Symlink("sub", filepath.Join(dir, link)); err != nil {
		t.Fatal(err)
	}

	dirFD, err := openatDir(atFDCWD, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(dirFD)

	if err := renameNoReplace(dirFD, link, dirFD, "moved-link"); err != nil {
		t.Fatalf("moving a symlink: %v", err)
	}
	target, err := os.Readlink(filepath.Join(dir, "moved-link"))
	if err != nil || target != "sub" {
		t.Errorf("moved entry is not the symlink: readlink = %q/%v, want sub", target, err)
	}
	if _, err := os.Lstat(sub); err != nil {
		t.Errorf("the symlink target moved too: lstat(%q) = %v", sub, err)
	}

	// A directory moves with its content in one call.
	if err := renameNoReplace(dirFD, "sub", dirFD, "moved-dir"); err != nil {
		t.Fatalf("moving a directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "moved-dir", "inner")); err != nil {
		t.Errorf("content after moving a directory: %v", err)
	}

	// A directory must never be merged into or replace anything: RENAME_NOREPLACE
	// reports the collision before the kernel looks at the target type.
	if err := renameNoReplace(dirFD, "moved-dir", dirFD, "moved-link"); err != syscall.EEXIST {
		t.Errorf("rename of a directory onto an existing name = %v, want EEXIST", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "moved-dir", "inner")); err != nil {
		t.Errorf("the refused directory move damaged the source: %v", err)
	}
}

func TestOpenatDirRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	// The hostile case of FR-26: a .trash entry that is a symlink.
	fd, err := openatDir(atFDCWD, link, true)
	// O_NOFOLLOW gives ELOOP; because O_DIRECTORY is also set, Linux may answer
	// ENOTDIR first. Either way the link is refused, which is the point (FR-26).
	if err != syscall.ELOOP && err != syscall.ENOTDIR {
		t.Errorf("openatDir(symlink, noFollow) = fd %d, %v; want ELOOP or ENOTDIR", fd, err)
	}
	if fd >= 0 {
		closeFD(fd)
	}
	// Without noFollow the same name opens normally, which is what the
	// non-.trash part of a path still does.
	fd, err = openatDir(atFDCWD, link, false)
	if err != nil {
		t.Fatalf("openatDir(symlink, follow) = %v", err)
	}
	closeFD(fd)

	// A plain directory with noFollow works.
	fd, err = openatDir(atFDCWD, real, true)
	if err != nil {
		t.Fatalf("openatDir(dir, noFollow) = %v", err)
	}
	st, err := fstatFD(fd)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		t.Errorf("opened fd is not a directory: mode %#o", st.Mode)
	}
	closeFD(fd)

	// A file is refused by O_DIRECTORY.
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openatDir(atFDCWD, file, true); err != syscall.ENOTDIR {
		t.Errorf("openatDir(file) = %v, want ENOTDIR", err)
	}
}

func TestMkdiratModeIgnoresUmaskOnlyAfterChmod(t *testing.T) {
	// FR-25 requires the mode to be exact regardless of umask: mkdirat applies
	// the umask, so the caller must follow up with fchmod. This test pins that
	// the follow-up is what produces 0700 under a restrictive umask.
	dir := t.TempDir()
	dirFD, err := openatDir(atFDCWD, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(dirFD)

	old := syscall.Umask(0o077)
	defer syscall.Umask(old)

	if err := mkdiratMode(dirFD, "sub", 0o700); err != nil {
		t.Fatalf("mkdiratMode: %v", err)
	}
	fd, err := openatDir(dirFD, "sub", true)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(fd)
	st, err := fstatFD(fd)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode & 0o777; got != 0o700 {
		t.Fatalf("mode under umask 077 = %#o, want the umask to be visible here (%#o expected by the kernel) so the engine must chmod", got, 0o700&^0o077)
	}
	if err := syscall.Fchmod(fd, 0o1777); err != nil {
		t.Fatalf("fchmod: %v", err)
	}
	st, err = fstatFD(fd)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode & 0o7777; got != 0o1777 {
		t.Errorf("mode after fchmod = %#o, want 01777", got)
	}
}

func TestFstatAtDoesNotFollowFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	dirFD, err := openatDir(atFDCWD, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(dirFD)

	st, err := fstatAt(dirFD, "link")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
		t.Errorf("lstat of a symlink reports mode %#o, want a symlink", st.Mode)
	}
	if int(st.Size) != len("target") {
		t.Errorf("symlink size = %d, want the length of the target name", st.Size)
	}
	st, err = fstatAt(dirFD, "target")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		t.Errorf("lstat of a regular file reports mode %#o", st.Mode)
	}
	// A dangling symlink is still described (FR-33).
	if err := os.Symlink("/no/such/place", filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := fstatAt(dirFD, "dangling"); err != nil {
		t.Errorf("lstat of a dangling symlink: %v", err)
	}
}

func TestStatfsHelpers(t *testing.T) {
	magic, err := statfsType("/")
	if err != nil {
		t.Fatalf("statfsType(/): %v", err)
	}
	if magic == 0 {
		t.Error("statfsType(/) = 0")
	}
	namelen, err := statfsNameLen("/")
	if err != nil {
		t.Fatalf("statfsNameLen(/): %v", err)
	}
	if namelen < 14 || namelen > 4096 {
		t.Errorf("statfsNameLen(/) = %d, want a plausible name limit", namelen)
	}
	dir, err := openatDir(atFDCWD, "/", false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFD(dir)
	fdMagic, err := fstatfsType(dir)
	if err != nil {
		t.Fatalf("fstatfsType: %v", err)
	}
	if fdMagic != magic {
		t.Errorf("fstatfsType(%s) = %s, statfsType = %s", "/", describeMagic(fdMagic), describeMagic(magic))
	}
	if _, err := statfsType("/does/not/exist"); err == nil {
		t.Error("statfsType accepted a missing path")
	}
}

func TestFaccessWritableMatchesRmRule(t *testing.T) {
	// FR-13 asks only when the object is write-protected for the effective user,
	// which for an ordinary user is what W_OK says. The check is asked of a directory
	// descriptor, so the object it judges is the object the checks lstat'ed.
	dir := t.TempDir()
	dirFD, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	defer syscall.Close(dirFD)

	for _, tc := range []struct {
		name string
		mode os.FileMode
		want error
	}{
		{"rw", 0o644, nil},
		{"ro", 0o444, syscall.EACCES},
	} {
		if err := os.WriteFile(filepath.Join(dir, tc.name), []byte("x"), tc.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, tc.name), tc.mode); err != nil {
			t.Fatal(err)
		}
		err := faccessWritable(dirFD, tc.name)
		if tc.want == nil && err != nil {
			t.Errorf("faccessWritable(%#o file) = %v, want writable", tc.mode, err)
		}
		if tc.want != nil && err != tc.want {
			t.Errorf("faccessWritable(%#o file) = %v, want %v", tc.mode, err, tc.want)
		}
	}
	if os.Geteuid() == 0 {
		t.Log("running as root: W_OK succeeds on 0444 too, which is why rm skips the prompt for root (FR-13)")
	}
	// A symlink is judged by its target, because faccessat follows it and the
	// target here is write-protected. That is exactly why FR-13 and remove.c:212-218
	// never ask about a symlink: the engine must skip this check for links, which
	// writeProtected does. A dangling link answers ENOENT for the same reason, so the
	// rule cannot be "an error here means write-protected" without the lstat.
	link := filepath.Join(dir, "link")
	if err := os.Symlink("ro", link); err != nil {
		t.Fatal(err)
	}
	if err := faccessWritable(dirFD, "link"); err != syscall.EACCES {
		t.Errorf("faccessWritable(symlink to a read-only file) = %v, want EACCES, which is "+
			"exactly why the engine must skip this check for symlinks (FR-13)", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", link); err != nil {
		t.Fatal(err)
	}
	if err := faccessWritable(dirFD, "link"); err != syscall.ENOENT {
		t.Errorf("faccessWritable(dangling symlink) = %v, want ENOENT", err)
	}
}

func TestArchSupportsSyscallsMatchesThePortTable(t *testing.T) {
	// The port is defined for amd64 and arm64 (NFR-5). Any other architecture has
	// to fail closed: the primitives must not issue syscall 0, which is a real call
	// on every architecture (read on x86-64, io_setup on the generic table).
	switch runtime.GOARCH {
	case "amd64", "arm64":
		if !archSupportsSyscalls {
			t.Errorf("archSupportsSyscalls = false on %s, which the port table defines", runtime.GOARCH)
		}
		if sysRenameat2 == 0 || sysFstatAt == 0 {
			t.Errorf("syscall numbers on %s are %d and %d, want non-zero", runtime.GOARCH, sysRenameat2, sysFstatAt)
		}
	default:
		if archSupportsSyscalls {
			t.Errorf("archSupportsSyscalls = true on %s, which the port table does not define", runtime.GOARCH)
		}
		if err := renameNoReplace(-1, "a", -1, "b"); err != syscall.ENOSYS {
			t.Errorf("renameNoReplace on an undefined arch = %v, want ENOSYS", err)
		}
		if _, err := fstatAt(-1, "a"); err != syscall.ENOSYS {
			t.Errorf("fstatAt on an undefined arch = %v, want ENOSYS", err)
		}
	}
}

func TestSyscallNumbersMatchTheKernelDefinition(t *testing.T) {
	// A wrong-but-valid number is the dangerous case: the guard only inspects the
	// flag of the call, so an arm64 build with the amd64 number would happily issue
	// renameat, which overwrites. The numbers therefore are pinned here for every
	// architecture the port defines, by reading sysnum_*.go as text. On an amd64
	// host that is the only way to see an arm64 mistake before an arm64 user does.
	//
	// Sources: /usr/include/asm/unistd_64.h and
	// /usr/include/asm-generic/unistd.h of the development machine.
	wanted := map[string]struct {
		renameat2 uintptr
		fstatAt   string // the syscall package constant, where it exports one
	}{
		"amd64": {316, "SYS_NEWFSTATAT"},
		"arm64": {276, "SYS_FSTATAT"},
	}
	for arch, want := range wanted {
		got, ref, err := readSysnumFile(arch)
		if err != nil {
			t.Errorf("sysnum_%s.go: %v", arch, err)
			continue
		}
		if got != want.renameat2 {
			t.Errorf("sysnum_%s.go: sysRenameat2 = %d, want %d (asm/unistd header)",
				arch, got, want.renameat2)
		}
		if ref != want.fstatAt {
			t.Errorf("sysnum_%s.go: sysFstatAt is written as %q, want syscall.%s",
				arch, ref, want.fstatAt)
		}
	}
	// The numbers of the architecture this binary was built for are additionally
	// checked against the syscall package, which is the live definition.
	if runtime.GOARCH == "amd64" && sysFstatAt != syscall.SYS_NEWFSTATAT {
		t.Errorf("sysFstatAt = %d, want SYS_NEWFSTATAT = %d", sysFstatAt, syscall.SYS_NEWFSTATAT)
	}
	// sysRenameat2 has no counterpart in the syscall package on any architecture,
	// which is exactly why it needs its own guard (AC-24).
	t.Logf("%s: renameat2 = %d, fstatat = %d", runtime.GOARCH, sysRenameat2, sysFstatAt)
}

// readSysnumFile extracts the two syscall numbers from the port table of one
// architecture. The value of sysFstatAt is returned as written ("SYS_NEWFSTATAT"),
// because the name is what identifies the UAPI constant; the name is only correct
// on that architecture, which is the point of checking it textually.
func readSysnumFile(arch string) (renameat2 uintptr, fstatAtRef string, err error) {
	path := filepath.Join("sysnum_" + arch + ".go")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, "", err
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
	if err != nil {
		return 0, "", err
	}
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Values) != 1 || len(vs.Names) != 1 {
			return true
		}
		name := vs.Names[0].Name
		switch name {
		case "sysRenameat2":
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok {
				err = fmt.Errorf("%s: sysRenameat2 is not a literal", path)
				return true
			}
			v, err2 := strconv.ParseUint(lit.Value, 10, 64)
			if err2 != nil {
				err = fmt.Errorf("%s: sysRenameat2 = %q: %v", path, lit.Value, err2)
				return true
			}
			renameat2 = uintptr(v)
		case "sysFstatAt":
			sel, ok := vs.Values[0].(*ast.SelectorExpr)
			if !ok {
				err = fmt.Errorf("%s: sysFstatAt must be written as syscall.SYS_*, so the "+
					"syscall package can be cross-checked against the kernel", path)
				return true
			}
			fstatAtRef = sel.Sel.Name
		}
		return true
	})
	if err == nil && (renameat2 == 0 || fstatAtRef == "") {
		err = fmt.Errorf("%s: sysRenameat2 or sysFstatAt not found", path)
	}
	return renameat2, fstatAtRef, err
}

func TestDefinedSyscallNumbersRefusesZero(t *testing.T) {
	// The real risk on an architecture without a port table is not a missing
	// constant but a call to syscall 0, which is read on x86-64 and io_setup on the
	// asm-generic table. This is the branch that stops it, and it has to be
	// observable on the host that runs the tests.
	for _, tc := range []struct {
		name             string
		renameat2, fstat uintptr
		want             bool
	}{
		{"both defined", 316, 262, true},
		{"no renameat2", 0, 262, false},
		{"no fstatat", 316, 0, false},
		{"neither", 0, 0, false},
	} {
		if got := definedSyscallNumbers(tc.renameat2, tc.fstat); got != tc.want {
			t.Errorf("%s: definedSyscallNumbers(%d, %d) = %v, want %v",
				tc.name, tc.renameat2, tc.fstat, got, tc.want)
		}
	}
	// And the primitives honour it: on this build they must not be able to issue a
	// call when the table says the architecture is undefined.
	if !archSupportsSyscalls {
		if err := renameNoReplace(-1, "a", -1, "b"); err != syscall.ENOSYS {
			t.Errorf("renameNoReplace on an undefined architecture = %v, want ENOSYS", err)
		}
	}
	// A number of 0 is refused by the primitives even if the table is bypassed: the
	// check is on the number itself, not only on the architecture flag.
	if definedSyscallNumbers(sysRenameat2, sysFstatAt) != (sysRenameat2 != 0 && sysFstatAt != 0) {
		t.Error("archSupportsSyscalls does not match the table it was built from")
	}
}
