package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The basket discovery and its safety checks (FR-25, FR-26, FR-27, FR-28), plus the
// §6 environment hooks. Everything is built under t.TempDir(): no test creates
// anything inside a real `.trash`. The "root" here is an ordinary directory, which
// is exactly what openTrashDirs is handed once fsRootOf has picked a real one.
//
// The owner-mismatch cases of FR-26 need a second uid, so they belong to the
// root-only suite of stage 4 (§13 "Root-only"). What is checked here is what an
// unprivileged run can reach: mode, sticky, symlink, not-a-directory.

func TestOpenTrashDirsCreatesTheBasket(t *testing.T) {
	root := t.TempDir()
	uid, err := trashUID()
	if err != nil {
		t.Fatal(err)
	}
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatalf("openTrashDirs: %v", err)
	}
	defer d.close()

	trashPath := filepath.Join(root, trashDirName)
	uidPath := filepath.Join(trashPath, strconv.Itoa(uid))
	if d.trashPath != trashPath || d.uidPath != uidPath {
		t.Errorf("paths = %q, %q, want %q and %q", d.trashPath, d.uidPath, trashPath, uidPath)
	}
	// FR-25: the modes the specification promises, not what umask left behind.
	trashSt := mustLstat(t, trashPath)
	if trashSt.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		t.Errorf("%q is not a directory: mode %o", trashPath, trashSt.Mode)
	}
	if trashSt.Mode&0o7777 != 0o1777 {
		t.Errorf("%q mode = %o, want 1777 (shared, sticky)", trashPath, trashSt.Mode&0o7777)
	}
	uidSt := mustLstat(t, uidPath)
	if uidSt.Mode&0o777 != perUserMode {
		t.Errorf("%q mode = %o, want 700", uidPath, uidSt.Mode&0o777)
	}
	if int(uidSt.Uid) != uid {
		t.Errorf("%q owned by %d, want %d", uidPath, uidSt.Uid, uid)
	}
	// The descriptors must refer to *those* directories: FR-27 rests on it.
	for _, tc := range []struct {
		name string
		fd   int
		want syscall.Stat_t
	}{
		{"trashFD", d.trashFD, trashSt},
		{"uidFD", d.uidFD, uidSt},
	} {
		got, err := fstatFD(tc.fd)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Ino != tc.want.Ino || got.Dev != tc.want.Dev {
			t.Errorf("%s refers to %d:%d, want %d:%d", tc.name, got.Dev, got.Ino, tc.want.Dev, tc.want.Ino)
		}
	}
}

func mustLstat(t *testing.T, path string) syscall.Stat_t {
	t.Helper()
	st, err := lstatPath(path)
	if err != nil {
		t.Fatalf("lstat %q: %v", path, err)
	}
	return st
}

func TestOpenTrashDirsIsIdempotent(t *testing.T) {
	root := t.TempDir()
	first, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	firstSt, err := fstatFD(first.uidFD)
	if err != nil {
		t.Fatal(err)
	}
	second, err := openTrashDirs(root)
	if err != nil {
		t.Fatalf("a second call changed something: %v", err)
	}
	defer second.close()
	secondSt, err := fstatFD(second.uidFD)
	if err != nil {
		t.Fatal(err)
	}
	if firstSt.Ino != secondSt.Ino {
		t.Errorf("the second call moved into a different directory: %d then %d", firstSt.Ino, secondSt.Ino)
	}
	if mode := secondSt.Mode & 0o777; mode != perUserMode {
		t.Errorf("the second call left mode %o, want 700", mode)
	}
	first.close()
}

// TestOpenTrashDirsModesIgnoreUmask is the FR-25 promise in the form that can fail:
// under a hostile umask the directories would come out narrower than specified, and
// the next user would find a basket they cannot use.
func TestOpenTrashDirsModesIgnoreUmask(t *testing.T) {
	// syscall.Umask is process-wide: this suite never calls t.Parallel, and the
	// deferred restore keeps the umask of the process intact for the other tests.
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatalf("openTrashDirs with umask 0077: %v", err)
	}
	defer d.close()
	if mode := mustLstat(t, d.trashPath).Mode & 0o7777; mode != 0o1777 {
		t.Errorf("%q mode = %o under umask 0077, want 1777", d.trashPath, mode)
	}
	if mode := mustLstat(t, d.uidPath).Mode & 0o777; mode != perUserMode {
		t.Errorf("%q mode = %o under umask 0077, want 700", d.uidPath, mode)
	}
}

func TestOpenTrashDirsRefusesUnsafeBasket(t *testing.T) {
	uid := os.Getuid()
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, root string)
		want    string
	}{
		{
			name: "world-writable without sticky",
			prepare: func(t *testing.T, root string) {
				path := filepath.Join(root, trashDirName)
				if err := os.Mkdir(path, 0o777); err != nil {
					t.Fatal(err)
				}
				// os.Mkdir applies the umask, and Chmod cannot add the sticky bit
				// afterwards on every filesystem; chmod(2) can.
				if err := syscall.Chmod(path, 0o777); err != nil {
					t.Fatal(err)
				}
			},
			want: "world-writable without the sticky bit",
		},
		{
			name: "the basket is a symlink",
			prepare: func(t *testing.T, root string) {
				away := t.TempDir()
				if err := os.Symlink(away, filepath.Join(root, trashDirName)); err != nil {
					t.Fatal(err)
				}
			},
			want: "symbolic link",
		},
		{
			name: "the basket is a plain file",
			prepare: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, trashDirName), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "not a directory",
		},
		{
			name: "the per-user directory is group-readable",
			prepare: func(t *testing.T, root string) {
				path := filepath.Join(root, trashDirName, strconv.Itoa(uid))
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0o750); err != nil {
					t.Fatal(err)
				}
			},
			want: "mode is 750, want 700",
		},
		{
			name: "the per-user directory is a symlink",
			prepare: func(t *testing.T, root string) {
				away := t.TempDir()
				trash := filepath.Join(root, trashDirName)
				if err := os.Mkdir(trash, 0o1777); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(away, filepath.Join(trash, strconv.Itoa(uid))); err != nil {
					t.Fatal(err)
				}
			},
			want: "symbolic link",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.prepare(t, root)
			d, err := openTrashDirs(root)
			if err == nil {
				d.close()
				t.Fatalf("an unsafe basket was accepted: %+v", d)
			}
			if !strings.Contains(err.Error(), "unsafe trash directory") {
				t.Errorf("error = %q, want the FR-26 diagnostic", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to say %q", err, tc.want)
			}
		})
	}
}

// TestOpenTrashDirsHintIsTheSpecifiedOne covers FR-28 with the message of AC-9:
// what failed, and the command that fixes it — naming the filesystem root, not the
// basket path.
func TestOpenTrashDirsHintIsTheSpecifiedOne(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("as root a read-only directory is still writable; the hint is not expected")
	}
	root := t.TempDir()
	// A directory we own but may not write to: mkdirat answers EACCES for an
	// unprivileged user exactly as it would on a root-owned filesystem.
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	_, err := openTrashDirs(root)
	if err == nil {
		t.Fatal("a read-only root accepted the basket")
	}
	want := fmt.Sprintf("cannot create %s: permission denied (create it as root: trash --init %s)",
		quoteName(filepath.Join(root, trashDirName)), root)
	if err.Error() != want {
		t.Errorf("error =\n%s\nwant\n%s", err, want)
	}
}

// TestOpenTrashDirsUnsafeMessageIsExact pins the FR-26 text as a whole string rather
// than as a substring, and with a path that needs FR-10 quoting: the other cases
// compare fragments, so a change of quoting style passed them (N-d).
func TestOpenTrashDirsUnsafeMessageIsExact(t *testing.T) {
	root := filepath.Join(t.TempDir(), "two words")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, trashDirName)
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := openTrashDirs(root)
	if err == nil {
		t.Fatal("a plain file was accepted as the basket")
	}
	want := "unsafe trash directory " + quoteName(path) + ": unexpected owner or mode (it is not a directory)"
	if err.Error() != want {
		t.Errorf("error =\n%s\nwant\n%s", err, want)
	}
}

func TestOpenTrashDirsRefusesANonCanonicalRoot(t *testing.T) {
	for _, root := range []string{"relative", "/tmp/../tmp", "/tmp/."} {
		if _, err := openTrashDirs(root); err == nil {
			t.Errorf("openTrashDirs(%q) accepted a non-canonical root", root)
		}
	}
}

// TestTrashDirsOperationsAreDirfdRelative is FR-27 in the form that catches what it
// protects against: the path is replaced by a symlink *after* the basket was
// opened, and an implementation that re-resolved the path would write elsewhere.
func TestTrashDirsOperationsAreDirfdRelative(t *testing.T) {
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()

	// Move the real directory aside and put a link to a *different* directory where
	// its path points. A decoy is what makes the test mean something: with the link
	// pointing back at the same directory, an implementation that re-resolved the path
	// would write to the same place and the test would pass (M-4c).
	aside := filepath.Join(root, "aside")
	decoy := filepath.Join(root, "decoy")
	if err := os.Mkdir(decoy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(d.uidPath, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, d.uidPath); err != nil {
		t.Fatal(err)
	}
	if err := mkdiratMode(d.uidFD, "inside", 0o700); err != nil {
		t.Fatalf("mkdirat through uidFD: %v", err)
	}
	if _, err := lstatPath(filepath.Join(aside, "inside")); err != nil {
		t.Errorf("the entry did not land in the opened directory: %v", err)
	}
	if _, err := lstatPath(filepath.Join(decoy, "inside")); err == nil {
		t.Error("the entry landed in the decoy: the path was re-resolved instead of using the descriptor")
	}
	// A fresh open must now refuse: the component is a link.
	if _, err := openTrashDirs(root); err == nil {
		t.Error("openTrashDirs accepted a basket replaced by a symlink")
	}
}

// --- The §6 hooks. The half that matters in each case is the default: an unset
// variable must not change anything at all.

func TestTrashDirNameEnvOverride(t *testing.T) {
	t.Setenv(trashDirNameVar, "")
	got, err := trashDirNameFromEnv()
	if err != nil || got != trashDirName {
		t.Errorf("TRASH_DIRNAME unset = %q, %v, want the constant %q", got, err, trashDirName)
	}
	root := t.TempDir()
	d, err := openTrashDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	d.close()
	if _, err := lstatPath(filepath.Join(root, trashDirName)); err != nil {
		t.Errorf("with no override the constant was not used: %v", err)
	}

	t.Setenv(trashDirNameVar, "trash-can")
	if got, err := trashDirNameFromEnv(); err != nil || got != "trash-can" {
		t.Fatalf("TRASH_DIRNAME = %q, %v, want trash-can", got, err)
	}
	root2 := t.TempDir()
	d2, err := openTrashDirs(root2)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.close()
	if d2.trashPath != filepath.Join(root2, "trash-can") {
		t.Errorf("trashPath = %q, want the override", d2.trashPath)
	}
	if _, err := lstatPath(filepath.Join(root2, "trash-can")); err != nil {
		t.Errorf("the override directory was not created: %v", err)
	}
	if _, err := lstatPath(filepath.Join(root2, trashDirName)); err == nil {
		t.Error("the default name was created as well")
	}
}

// TestTrashDirNameOverrideCannotLeaveTheRoot is the M-2 regression. Every value here
// used to reach mkdirat and fchmod: "." and ".." chmod 1777'd the file system root
// and its parent, an absolute name did it to whatever directory it named, and no
// basket appeared under the root. The test asserts both halves — the refusal, and
// that nothing on disk changed.
func TestTrashDirNameOverrideCannotLeaveTheRoot(t *testing.T) {
	for _, name := range []string{".", "..", "/tmp/elsewhere", "a/b", "../up", "/absolute"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			// A directory above the root, to catch the ".." case, and one that an
			// absolute value could name.
			parent := filepath.Dir(root)
			parentBefore := modeOf(t, parent)
			away := t.TempDir()
			awayBefore := modeOf(t, away)
			t.Setenv(trashDirNameVar, name)
			if _, err := openTrashDirs(root); err == nil {
				t.Errorf("TRASH_DIRNAME=%q was accepted", name)
			} else if !strings.Contains(err.Error(), "is not a directory name") {
				t.Errorf("error = %q, want the §6 refusal for a malformed value", err)
			}
			if modeOf(t, parent) != parentBefore {
				t.Errorf("the mode of %q changed: %o -> %o", parent, parentBefore, modeOf(t, parent))
			}
			if modeOf(t, away) != awayBefore {
				t.Errorf("the mode of %q changed: %o -> %o", away, awayBefore, modeOf(t, away))
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("%q created %v under the root", name, entries)
			}
		})
	}
}

func modeOf(t *testing.T, path string) uint32 {
	t.Helper()
	return uint32(mustLstat(t, path).Mode & 0o7777)
}

func TestTrashUIDEnvOverride(t *testing.T) {
	t.Setenv(trashUIDVar, "")
	uid, err := trashUID()
	if err != nil {
		t.Fatal(err)
	}
	if uid != os.Getuid() {
		t.Errorf("TRASH_FORCE_UID unset = %d, want the real uid %d", uid, os.Getuid())
	}
	// The value selects the subdirectory *name* only: the directory is still created
	// by us and owned by us, and FR-26 compares ownership against the real uid. So a
	// forced uid works as a test layout and still cannot point at another user's
	// basket, which would be owned by them and refuse both the check and the open.
	t.Setenv(trashUIDVar, "6001")
	forced, err := openTrashDirs(t.TempDir())
	if err != nil {
		t.Fatalf("a forced uid must select the directory, not fail the owner check: %v", err)
	}
	defer forced.close()
	if filepath.Base(forced.uidPath) != "6001" {
		t.Errorf("uidPath = %q, want the …/6001 directory", forced.uidPath)
	}
	if forced.owner != os.Getuid() {
		t.Errorf("ownership was checked against %d, want the real uid %d", forced.owner, os.Getuid())
	}
	if st := mustLstat(t, forced.uidPath); int(st.Uid) != os.Getuid() {
		t.Errorf("%q is owned by %d, want the real uid %d", forced.uidPath, st.Uid, os.Getuid())
	}
	// A directory that really belongs to another uid stays shut: it is 0700, so even
	// a check that only looked at the name could not read it. That is the kernel's
	// guarantee, not ours — recorded here so the hook is never read as an identity.
	if os.Getuid() == 0 {
		t.Skip("as root the 0700 argument below does not apply")
	}

	t.Setenv(trashUIDVar, "not-a-uid")
	if _, err := trashUID(); err == nil {
		t.Error("TRASH_FORCE_UID=not-a-uid was accepted")
	}
	t.Setenv(trashUIDVar, "-1")
	if _, err := trashUID(); err == nil {
		t.Error("a negative uid was accepted")
	}
}

func TestDirForInitHint(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/.trash", "/"},
		{"/boot/.trash", "/boot"},
		{"/srv/data/.trash", "/srv/data"},
		{"/.trash/", "/"},
	} {
		if got := dirForInitHint(tc.path); got != tc.want {
			t.Errorf("dirForInitHint(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// The path of the basket on the root filesystem is "/.trash", not "//.trash". The
// string is what the user reads in the refusal of FR-28 and in the -v line, and a
// leading "//" is implementation-defined in POSIX, so the doubled separator is not a
// cosmetic difference.
//
// The string is read from the same expression openTrashDirs builds, and the refusal is
// only read where creating it cannot succeed. Reading it out of a refusal alone — which is
// what the first version did — is a litter machine on any host where / is writable by the
// user (containers, this sandbox): openTrashDirs("/") creates /.trash/<uid> and leaves it
// there, which is a basket at the root of somebody's filesystem made by a test (finding 3
// of the 2d review, and the reason the hygiene line of the gate now names / as well).
func TestBasketPathOfTheFilesystemRootHasNoDoubleSlash(t *testing.T) {
	if got := cleanMountPath(joinOperandPath("/", trashDirName)); got != "/.trash" {
		t.Errorf("the basket of / is %q, want %q", got, "/.trash")
	}

	if os.Geteuid() == 0 {
		t.Skip("root can create /.trash, and the refusal is the thing being read here")
	}
	if faccessWritable(atFDCWD, "/") == nil {
		t.Skip("/ is writable here: reading the refusal would create /.trash, and a test " +
			"must not leave a basket at the root of the machine")
	}
	_, err := openTrashDirs("/")
	if err == nil {
		t.Skip("the basket of / already exists and is usable by this user")
	}
	text := err.Error()
	if strings.Contains(text, "//") {
		t.Errorf("error = %q, want no doubled separator in the path", text)
	}
	if !strings.Contains(text, quoteName("/.trash")) {
		t.Errorf("error = %q, want it to name %s", text, quoteName("/.trash"))
	}
}
