package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The tests here are the ones that prove 1c2: what moves, what is refused, what the
// journal says about it, and that the two records around the rename are written in the
// order FR-42 promises. They run against the real filesystem the scratch directory is
// on, because the primitive under test is a rename: a fake would prove the wiring and
// nothing about the kernel's answer.

// testStamp is the clock every move test pins, so a name in the basket can be
// predicted without reading the directory back.
var testStamp = time.Date(2026, 11, 28, 11, 22, 33, 0, time.UTC)

func fixedMoveClock(t *testing.T) {
	t.Helper()
	old := trashTime
	trashTime = func() time.Time { return testStamp }
	t.Cleanup(func() { trashTime = old })
}

// basketOf returns the basket directory the engine will use for a path, which is what
// a test needs in order to look at the result without duplicating the lookup.
func basketOf(t *testing.T, path string) *trashDirs {
	t.Helper()
	sel, err := fsRootOf(filepath.Dir(path))
	if err != nil {
		t.Fatalf("fsRootOf(%s): %v", filepath.Dir(path), err)
	}
	dirs, err := openTrashDirs(sel.root)
	if err != nil {
		t.Fatalf("openTrashDirs(%s): %v", sel.root, err)
	}
	t.Cleanup(dirs.close)
	return dirs
}

// journalLinesOf reads the journal of a basket as text lines. The tests read it through
// the path rather than readIndex because they assert on the *lines*: the pair
// staged/trashed, the order they were appended in, and the reason written next to a
// failed phase (FR-42, FR-44).
func journalLinesOf(t *testing.T, dirs *trashDirs) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dirs.uidPath, indexName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read %s: %v", indexName, err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestObjectTypeNameCoversEveryMode(t *testing.T) {
	// FR-41 lists the set; a mode outside it must not be described by accident.
	tests := []struct {
		mode uint32
		want string
	}{
		{syscall.S_IFREG | 0o644, "file"},
		{syscall.S_IFDIR | 0o755, "dir"},
		{syscall.S_IFLNK | 0o777, "symlink"},
		{syscall.S_IFIFO | 0o644, "fifo"},
		{syscall.S_IFSOCK | 0o755, "socket"},
		{syscall.S_IFCHR | 0o666, "chardev"},
		{syscall.S_IFBLK | 0o660, "blockdev"},
		{0, "unknown"},
	}
	for _, tc := range tests {
		if got := objectTypeName(tc.mode); got != tc.want {
			t.Errorf("objectTypeName(%#o) = %q, want %q", tc.mode, got, tc.want)
		}
	}
}

func TestClassifyOperandFollowsFR9(t *testing.T) {
	dir := t.TempDir()
	fixedMoveClock(t)
	file := filepath.Join(dir, "plain-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty-dir")
	full := filepath.Join(dir, "full-dir")
	for _, d := range []string{empty, full} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	inner := filepath.Join(full, "inner")
	if err := os.WriteFile(inner, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link-to-file")
	if err := os.Symlink("plain-file", link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}

	tests := []struct {
		name      string
		path      string
		recursive bool
		dir       bool
		wantErrno syscall.Errno
	}{
		{"file needs no flag", file, false, false, 0},
		{"symlink needs no flag", link, false, false, 0},
		{"fifo needs no flag", fifo, false, false, 0},
		{"directory without flags", empty, false, false, syscall.EISDIR},
		{"directory with -r", full, true, false, 0},
		{"empty directory with -d", empty, false, true, 0},
		{"non-empty directory with -d", full, false, true, syscall.ENOTEMPTY},
		{"-d and -r together moves", full, true, true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			view := newFSView()
			ref, err := checkOperand(tc.path, view, checkPolicy{})
			if err != nil {
				t.Fatalf("checkOperand(%s): %v", tc.path, err)
			}
			defer ref.close()
			got := classifyOperand(&ref, tc.recursive, tc.dir)
			if tc.wantErrno == 0 {
				if got != nil {
					t.Fatalf("classifyOperand = %v, want nil", got)
				}
				return
			}
			if errnoOf(got) != tc.wantErrno {
				t.Fatalf("classifyOperand errno = %v, want %v (%v)", errnoOf(got), tc.wantErrno, got)
			}
			// The wording is the kernel's, which is what FR-9 quotes.
			if !strings.Contains(got.Error(), errnoReason(tc.wantErrno)) {
				t.Errorf("message %q does not contain %q", got, errnoReason(tc.wantErrno))
			}
		})
	}
}

func TestDirIsEmptyAnswersTheKernelQuestion(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	full := filepath.Join(dir, "full")
	onlySubdir := filepath.Join(dir, "subdir-only")
	for _, d := range []string{empty, full, onlySubdir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(full, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(onlySubdir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	dirFD, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dirFD)

	for _, tc := range []struct {
		name  string
		empty bool
	}{
		{"empty", true},
		{"full", false},
		{"subdir-only", false}, // a subdirectory is an entry: the kernel would say ENOTEMPTY
	} {
		// "empty" is also the proof that "." and ".." are skipped: the kernel lists
		// both for a directory that holds nothing else, so a scanner that counted them
		// would report every directory as non-empty and -d would refuse everything.
		t.Run(tc.name, func(t *testing.T) {
			got, err := dirIsEmpty(dirFD, tc.name)
			if err != nil {
				t.Fatalf("dirIsEmpty(%s): %v", tc.name, err)
			}
			if got != tc.empty {
				t.Errorf("dirIsEmpty(%s) = %v, want %v", tc.name, got, tc.empty)
			}
		})
	}
	if _, err := dirIsEmpty(dirFD, "absent"); err != syscall.ENOENT {
		t.Errorf("dirIsEmpty(absent) = %v, want ENOENT", err)
	}
	if _, err := dirIsEmpty(dirFD, "full/x"); err != syscall.ENOTDIR {
		t.Errorf("dirIsEmpty(file) = %v, want ENOTDIR", err)
	}
	// A final symlink is refused rather than followed into someone else's directory
	// (FR-27). The kernel answers ENOTDIR here, not ELOOP: with O_DIRECTORY set, the
	// "is this a directory" question is asked of the link itself before O_NOFOLLOW is
	// consulted, so the refusal is reported as "not a directory" on Linux. Pinned
	// because the exact errno is what reaches the user's message.
	if err := os.Symlink("empty", filepath.Join(dir, "to-empty")); err != nil {
		t.Fatal(err)
	}
	if _, err := dirIsEmpty(dirFD, "to-empty"); err != syscall.ENOTDIR {
		t.Errorf("dirIsEmpty(symlink) = %v, want ENOTDIR (FR-27)", err)
	}
}

// dtDir is DT_DIR. Nothing in the program reads d_type (see scanDirents for why), so
// the constant lives with the tests that build dirent records by hand, and they name
// "." with it instead of writing a bare 4.
const dtDir = 4

func TestScanDirentsCountsRealEntries(t *testing.T) {
	// Synthetic buffers: the malformed branches cannot be produced by a kernel, and
	// they are the ones where a wrong answer would call a non-empty directory empty.
	mk := func(reclen int, typ byte, name string) []byte {
		buf := make([]byte, reclen)
		putDirent64(buf, 1, typ, name)
		return buf
	}
	tests := []struct {
		name string
		buf  []byte
		want int
	}{
		{"empty buffer", nil, 0},
		{"only dot", mk(24, dtDir, "."), 0},
		{"dot and dotdot", append(mk(24, dtDir, "."), mk(24, dtDir, "..")...), 0},
		{"one file", mk(24, 8, "a"), 1},
		{"file with a padding-length name", mk(48, 8, "long-name"), 1},
		{"dotdot is not an entry", mk(24, dtDir, ".."), 0},
		{"name starting with dot is an entry", mk(24, 8, ".hidden"), 1},
		{"record shorter than the fixed part", []byte{1, 2, 3}, 1},
		{"record length below the name offset", mk(dirent64Name, 8, "x"), 1},
		{"record length longer than the buffer", mk(64, 8, "tail"), 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, got := scanDirents(tc.buf)
			if got != tc.want {
				t.Errorf("scanDirents = %d entries, want %d", got, tc.want)
			}
		})
	}
}

// putDirent64 writes one linux_dirent64 into a zeroed buffer.
func putDirent64(buf []byte, ino uint64, typ byte, name string) {
	buf[0] = byte(ino)
	buf[16] = byte(len(buf))
	buf[17] = byte(len(buf) >> 8)
	buf[dirent64Type] = typ
	copy(buf[dirent64Name:], name)
}

func TestIsDotEntryHandlesPadding(t *testing.T) {
	for _, tc := range []struct {
		name []byte
		want bool
	}{
		{[]byte{'.', 0, 0, 0}, true},
		{[]byte{'.', '.', 0, 0}, true},
		{[]byte{'.', 'x', 0}, false},
		{[]byte{'.', '.', 'y', 0}, false},
		// A name that is only padding cannot be ".": a record like this comes from a
		// broken or hostile filesystem, and counting it as an entry ("not empty") is
		// the answer that cannot delete a directory that still holds something.
		{[]byte{0}, false},
		{[]byte{}, false},
	} {
		if got := isDotEntry(tc.name); got != tc.want {
			t.Errorf("isDotEntry(%v) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestStopSignalFollowsARealSignal(t *testing.T) {
	// FR-37: catching the signal is what lets the exit code be 130 instead of the
	// kernel default. Sent to this process, with the handler installed first.
	st := installStopSignal()
	defer st.release()
	if st.stopped() {
		t.Fatal("a fresh stop signal is already stopped")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Skipf("kill(self, SIGTERM): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !st.stopped() {
		if time.Now().After(deadline) {
			t.Fatal("SIGTERM was not observed by the stop signal")
		}
		time.Sleep(time.Millisecond)
	}
	if !st.stopped() {
		t.Error("stopped() is not sticky after the signal was seen")
	}
}

// writableDirOnOtherDevice returns a directory the tests may write to that is *not* on
// the device of dir, or "" when the machine has none. Without a second writable
// filesystem the cross-device question can only be asked of a table that lies, which is
// what the checks test does; here the question is asked of two real devices, because this
// is the check whose answer decides whether a rename is even attempted (FR-21).
//
// /tmp and /dev/shm are separate tmpfs mounts on the machines this project is developed
// and tested on; anything else, and the test says so instead of asserting nothing.
//
// The answer is a subdirectory this helper creates and removes on the way out, not the
// candidate itself. A caller builds a basket under whatever it is given, so returning
// /dev/shm made the cross-device test write a real /dev/shm/.trash/<uid> into a shared
// filesystem and leave it there for the next run of the program.
func writableDirOnOtherDevice(t *testing.T, dir string) string {
	t.Helper()
	dev := deviceOf(t, dir)
	for _, cand := range []string{"/dev/shm", os.TempDir(), "/var/tmp"} {
		st, err := lstatPath(cand)
		if err != nil || st.Dev == dev {
			continue
		}
		sub := filepath.Join(cand, "trash-crossdev-"+strconv.Itoa(os.Getpid()))
		// The name carries this process's pid, so a directory under it can only be the
		// leftover of an earlier run of this very suite — a run under -count=2 finds it.
		// A fixture that does not remove what it creates is how /dev/shm got a basket.
		if _, err := lstatPath(sub); err == nil {
			t.Errorf("%s was left behind by an earlier run of this suite: a fixture removes what it creates", sub)
			if err := os.RemoveAll(sub); err != nil {
				t.Fatalf("remove the leftover %s: %v", sub, err)
			}
		}
		if err := os.Mkdir(sub, 0o700); err != nil && !os.IsExist(err) {
			continue
		}
		// The cleanup is registered before anything else is attempted under this
		// directory: a candidate that was created but failed the write probe used to be
		// abandoned here, and a directory left in a shared filesystem outlives the run.
		t.Cleanup(func() {
			if err := os.RemoveAll(sub); err != nil {
				t.Logf("cleanup %s: %v", sub, err)
			}
		})
		probe := filepath.Join(sub, "probe")
		f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			continue
		}
		f.Close()
		os.Remove(probe)
		return sub
	}
	return ""
}

func deviceOf(t *testing.T, path string) uint64 {
	t.Helper()
	st, err := lstatPath(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return st.Dev
}

// The offsets of linux_dirent64 are the one place where the program reads a kernel
// struct field by field. Nothing here can ask the kernel for that layout, so the test
// pins the constants against the standard library's mirror of the same ABI
// (syscall.Dirent, maintained against the kernel headers): a disagreement would mean the
// parser is walking a buffer it does not understand, and "the offsets moved" is the only
// way that happens without the code changing.
func TestDirentLayoutMatchesTheKernelMirror(t *testing.T) {
	var d syscall.Dirent
	for _, tc := range []struct {
		field string
		got   uintptr
		want  int
	}{
		{"Reclen", unsafe.Offsetof(d.Reclen), dirent64Reclen},
		{"Type", unsafe.Offsetof(d.Type), dirent64Type},
		// The name is the first byte after the fixed part; the mirror declares it as
		// an array, which is the kernel's zero-length tail.
		{"Name", unsafe.Offsetof(d.Name), dirent64Name},
	} {
		if int(tc.got) != tc.want {
			t.Errorf("offsetof(syscall.Dirent, %s) = %d, the program assumes %d",
				tc.field, tc.got, tc.want)
		}
	}
}
