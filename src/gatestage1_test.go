package main

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The tests here are stage 1's gate in the strict sense: they drive run() the way a user
// does, on filesystems this machine really has, and compare the answer with an independent
// source — df, the kernel's own refusals, the bytes left on disk. The unit tests of the
// same acceptance criteria check the decision; these check that the decision reaches the
// user and that the object ends up where the specification says it must.
//
// Two rules of hygiene, both learned the hard way in 1c2:
//
//   - a basket is never created under the name the program would use for real work. The §6
//     override gives each test a pid-suffixed name (testBasketOverride), so an interrupted
//     run leaves a directory no later run will pick up, and the fixture removes it;
//   - anything created at a shared root is removed by the test that created it, and the
//     gate command lists those roots afterwards to prove it.

// workDirIn makes a working directory *inside* a given filesystem rather than under TMPDIR.
// The difference matters: t.TempDir is always on one filesystem, and the point of these
// tests is to run on a chosen one. A root that cannot be written to is a machine without
// that subject, so the caller skips with the reason the kernel gave rather than failing.
func workDirIn(t *testing.T, root, prefix string) string {
	t.Helper()
	p, err := os.MkdirTemp(root, prefix)
	if err != nil {
		t.Skipf("no writable working directory under %s: %v", root, err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(p); err != nil {
			t.Logf("cleanup %s: %v", p, err)
		}
	})
	return p
}

// mountPointsUnderTest are the filesystem roots AC-8 has an opinion about: the temporary
// roots and the disk-backed one the gate names through TRASH_TEST_DISK_ROOT. Each is only
// used if it is present and writable, and every skipped root is logged — a silently
// skipped root is a hole in a gate.
func mountPointsUnderTest(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, cand := range diskRootCandidates() {
		dev, err := statDev(cand)
		if err != nil {
			t.Logf("AC-8: %s is not on this machine (%v): its case is skipped", cand, err)
			continue
		}
		// The criterion is about the root of a filesystem, not about a directory that
		// happens to be named like one: a candidate whose parent shares its device is
		// an ordinary directory, and the basket would be built at the parent's root.
		if cand != "/" {
			parentDev, err := statDev(filepath.Dir(cand))
			if err != nil || parentDev == dev {
				t.Logf("AC-8: %s is not a filesystem root here: its case is skipped", cand)
				continue
			}
		}
		// Writability is tested by trying, which is the only check that does not
		// depend on which access(2) semantics a given root implements.
		probe := filepath.Join(cand, ".trash-write-probe-"+strconv.Itoa(os.Getpid()))
		f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			t.Logf("AC-8: %s is not writable by this user (%v): its case is skipped", cand, err)
			continue
		}
		f.Close()
		os.Remove(probe)
		out = append(out, cand)
	}
	if len(out) == 0 {
		t.Skip("no writable filesystem root on this machine")
	}
	return out
}

// TestMoveLandsInTheBasketOfTheFilesystemRoot is AC-8: an operand's basket sits at the root
// of the operand's filesystem, not beside the operand, and the expected root comes from df
// rather than from this program's own table.
// movedNames lists what a run left in the per-user basket directory. The journal is
// excluded: it is the thing the tests read, not a thing that moved (the same exclusion
// testEngine.basketNames makes).
func movedNames(t *testing.T, uidDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(uidDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", uidDir, err)
	}
	var names []string
	for _, en := range entries {
		if en.Name() == indexName {
			continue
		}
		names = append(names, en.Name())
	}
	sort.Strings(names)
	return names
}

func TestMoveLandsInTheBasketOfTheFilesystemRoot(t *testing.T) {
	for _, root := range mountPointsUnderTest(t) {
		t.Run(strings.Trim(root, "/"), func(t *testing.T) {
			work := workDirIn(t, root, "trash-ac8-")
			victim := filepath.Join(work, "x")
			if err := os.WriteFile(victim, []byte("payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			basket := testBasketOverride(t, work, "trash-ac8")

			// The expectation is df's answer about the operand's own path (AC-8).
			if want := mountPointFromCoreutils(t, victim); filepath.Dir(basket) != want {
				t.Fatalf("the basket would be built at %s, df says the filesystem root is %s",
					filepath.Dir(basket), want)
			}

			code, _, errOut := runOnce(t, victim)
			if code != exitOK {
				t.Fatalf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
			}
			if _, err := lstatPath(victim); !os.IsNotExist(err) {
				t.Errorf("%s is still in place: nothing moved", victim)
			}

			uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))
			names := movedNames(t, uidDir)
			if len(names) != 1 || !strings.HasSuffix(names[0], "-x") {
				t.Fatalf("the basket holds %v, want one name ending in -x", names)
			}
			data, err := os.ReadFile(filepath.Join(uidDir, names[0]))
			if err != nil || string(data) != "payload" {
				t.Errorf("moved content = %q, %v, want %q", data, err, "payload")
			}
		})
	}
}

// TestPseudoFilesystemRefusalEndToEnd is AC-9: the refusal of /proc and /sys reaches the
// user in FR-22's wording, exits 1, and leaves the operand where it was. The unit test of
// the same rule checks the decision; this one checks that a user sees it.
func TestPseudoFilesystemRefusalEndToEnd(t *testing.T) {
	tests := []struct {
		path   string
		fstype string
	}{
		{"/proc/self/environ", "proc"},
		{"/sys/kernel/notes", "sysfs"},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			if _, err := lstatPath(tc.path); err != nil {
				t.Skipf("%s is not here (%v): there is nothing to refuse", tc.path, err)
			}
			code, out, errOut := runOnce(t, tc.path)
			if code != exitFailure {
				t.Errorf("exit = %d, want %d", code, exitFailure)
			}
			if out != "" {
				t.Errorf("stdout = %q, want empty", out)
			}
			want := "trash: cannot move " + quoteName(tc.path) +
				": pseudo filesystem '" + tc.fstype + "' is not supported\n"
			if errOut != want {
				t.Errorf("stderr = %q, want %q", errOut, want)
			}
			if _, err := lstatPath(tc.path); err != nil {
				t.Errorf("%s became unreachable: %v", tc.path, err)
			}
		})
	}
}

// TestFilesystemRootAndBasketOperandsRefuse is AC-10, both halves: an operand that *is* a
// filesystem root is refused, because the basket would have to be built inside the tree
// being moved, and an operand already inside a basket is refused rather than moved deeper
// into it.

// sectionRootOperand names a path that is the root of a filesystem *on this machine*, or
// skips the test.
//
// The candidates are the roots the other tests already use, and the predicate is the
// kernel's rather than the name: a filesystem root sits on a different device than the
// directory above it. Trusting the name is what makes a machine with a different mount
// table report a defect it does not have — where a candidate is an ordinary directory of
// the root filesystem, the refusal there is about a nested mount or about nothing at all,
// and the test would be comparing that against the line AC-10 quotes.
func sectionRootOperand(t *testing.T) string {
	t.Helper()
	for _, cand := range append(diskRootCandidates(), "/") {
		dev, err := statDev(cand)
		if err != nil {
			continue
		}
		if cand != "/" {
			parentDev, err := statDev(filepath.Dir(cand))
			if err != nil || parentDev == dev {
				continue
			}
		}
		return cand
	}
	t.Skip("no filesystem root to name as an operand on this machine")
	return ""
}
func TestFilesystemRootAndBasketOperandsRefuse(t *testing.T) {
	t.Run("filesystem root", func(t *testing.T) {
		root := sectionRootOperand(t)
		code, out, errOut := runOnce(t, root)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty", out)
		}
		want := "trash: cannot move " + quoteName(root) + ": filesystem root\n"
		if errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
	})

	t.Run("operand inside a basket", func(t *testing.T) {
		dir := t.TempDir()
		basket := testBasketOverride(t, dir, "trash-ac10")
		uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))
		// A basket is only a basket once it exists. The fixture gives the name and the
		// removal; the tree inside is built here the way a previous run would have
		// left it.
		if err := os.MkdirAll(uidDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Chmod(uidDir, perUserMode); err != nil {
			t.Fatal(err)
		}
		inside := filepath.Join(uidDir, "already-there")
		if err := os.WriteFile(inside, []byte("keep me"), 0o600); err != nil {
			t.Fatal(err)
		}

		code, out, errOut := runOnce(t, inside)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty", out)
		}
		want := "trash: cannot move " + quoteName(inside) + ": already in a trash directory\n"
		if errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
		if _, err := lstatPath(inside); err != nil {
			t.Errorf("the operand inside the basket was touched: %v", err)
		}
	})

	// The order of the two checks is a promise as well: a name under a basket that is not
	// there is a missing file, and that is what rm answers. Answering "already in a trash
	// directory" instead would hide a typo behind a policy message.
	t.Run("a missing name under a basket is still a missing file", func(t *testing.T) {
		dir := t.TempDir()
		missing := filepath.Join(dir, ".trash", "1000", "nope")
		code, _, errOut := runOnce(t, missing)
		if code != exitFailure {
			t.Errorf("exit = %d, want %d", code, exitFailure)
		}
		want := "trash: cannot move " + quoteName(missing) + ": No such file or directory\n"
		if errOut != want {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
	})
}

// TestSameNameOperandsInOneSecond is AC-13: with the clock pinned, the second operand of a
// base name gets -1 and the third -2. The fixed clock removes the race the AC warns about
// rather than sleeping on it, so the answer is the same on a loaded machine.
func TestSameNameOperandsInOneSecond(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	basket := testBasketOverride(t, dir, "trash-ac13")
	uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))

	// Three sources with the same base name: it is the name in the basket that collides,
	// not the path, so the sources have to live in three different directories.
	var operands []string
	for i := 0; i < 3; i++ {
		sub := filepath.Join(dir, "src"+strconv.Itoa(i))
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(sub, "report.pdf")
		if err := os.WriteFile(p, []byte("copy "+strconv.Itoa(i)), 0o600); err != nil {
			t.Fatal(err)
		}
		operands = append(operands, p)
	}

	code, _, errOut := runOnce(t, operands...)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
	}

	base := "261128112233-report.pdf" // the stamp fixedMoveClock installs
	want := []string{base, base + "-1", base + "-2"}
	got := movedNames(t, uidDir)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the basket holds %v, want %v", got, want)
	}
	// Every copy is still there. Which suffix each one got is the journal's business (the
	// sources shared a name and the run raced nothing but itself), so what is checked here
	// is that no copy was overwritten by the next one.
	var contents []string
	for _, name := range got {
		data, err := os.ReadFile(filepath.Join(uidDir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		contents = append(contents, string(data))
	}
	sort.Strings(contents)
	if strings.Join(contents, " ") != "copy 0 copy 1 copy 2" {
		t.Errorf("the basket holds %v, want the three distinct copies", contents)
	}
}

// TestLongNameFitsTheTargetFilesystem is the second half of AC-13 on a real filesystem
// rather than a computed limit. The longest name a Linux filesystem accepts is 255 bytes,
// so that is the subject: the spec's 300-byte case cannot exist as a source name, and
// 255 exercises the same truncation and the same reserve.
func TestLongNameFitsTheTargetFilesystem(t *testing.T) {
	fixedMoveClock(t)
	dir := t.TempDir()
	basket := testBasketOverride(t, dir, "trash-ac13long")
	uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))

	long := strings.Repeat("n", 255)
	victim := filepath.Join(dir, long)
	if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runOnce(t, victim)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
	}
	names := movedNames(t, uidDir)
	if len(names) != 1 {
		t.Fatalf("the basket holds %v, want one name", names)
	}
	// FR-31: a truncated name stays two reserves under the limit so that the widest
	// collision counter still fits beside it.
	if len(names[0]) > defaultNameMax-truncatedMaxSlack {
		t.Errorf("basket name is %d bytes, want at most %d",
			len(names[0]), defaultNameMax-truncatedMaxSlack)
	}
	if !strings.HasPrefix(names[0], "261128112233-") {
		t.Errorf("basket name = %q, want the pinned stamp", names[0])
	}
	if _, err := lstatPath(filepath.Join(uidDir, names[0])); err != nil {
		t.Errorf("the moved object cannot be found in the basket: %v", err)
	}
	if _, err := lstatPath(victim); !os.IsNotExist(err) {
		t.Errorf("%s is still in place: the move did not happen", victim)
	}
}

// TestWordsThatAreSubcommandsElsewhereAreOperands is AC-2 (FR-2): this program has no
// subcommands, so `trash list` means the file named list in the working directory. The
// words are the mode names of the later stages, which is what makes the test worth having:
// a parser that grew subcommands would answer these invocations with a listing or a
// restore instead of moving the file the user named.
//
// The operand is given as a bare word, because that is the only form that can tell the two
// readings apart — a path like dir/list never looks like a subcommand.
func TestWordsThatAreSubcommandsElsewhereAreOperands(t *testing.T) {
	for _, word := range []string{"list", "restore", "purge", "fsck", "init"} {
		t.Run(word, func(t *testing.T) {
			dir := t.TempDir()
			basket := testBasketOverride(t, dir, "trash-ac2")
			uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))
			if err := os.WriteFile(filepath.Join(dir, word), []byte("a file"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)

			code, out, errOut := runOnce(t, word)
			if code != exitOK {
				t.Fatalf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
			}
			if out != "" || errOut != "" {
				t.Errorf("output = %q/%q, want silence: a word alone is an operand, not a mode", out, errOut)
			}
			if _, err := lstatPath(word); !os.IsNotExist(err) {
				t.Errorf("%s is still in place: it was not treated as an operand", word)
			}
			names := movedNames(t, uidDir)
			if len(names) != 1 || !strings.HasSuffix(names[0], "-"+word) {
				t.Errorf("the basket holds %v, want one object named after %q", names, word)
			}
		})
	}
}
