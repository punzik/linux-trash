package main

// The `--fs` selector of `--list` (FR-50), kept apart from the listing tests because the
// questions here are about *which filesystem* a path names, not about what the basket of a
// filesystem holds. Both of the properties below were found before any test asked them: the
// selector is the only part of `--list` that answers with a path, and a path is where a
// program quietly starts talking about something else.
//
// The fixture in TestFSSelectorIsResolvedTheWayTheMoveResolves declares two filesystems
// inside one scratch directory — the way the parity harness declares one — because a
// selector that only ever sees one filesystem cannot be shown to be wrong.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestListRefusesAnUnusableFSOption covers the two ways `--fs` goes wrong on the way to an
// answer rather than producing one. A path that does not exist is the dangerous one:
// the filesystem is chosen by the longest mount point that is a prefix of the path, so
// `--fs=/nope` on a machine without that directory selects the filesystem `/nope` sits in,
// prints that basket, and exits 0. A typo would read as an empty basket on the wrong
// disk, which is worse than an error. An empty value would be the same class of answer:
// `--fs=` names no filesystem, and the working directory is not what the user wrote.
func TestListRefusesAnUnusableFSOption(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	t.Run("a path that does not exist", func(t *testing.T) {
		missing := filepath.Join(s.root, "not-here")
		code, out, errOut := runFrom(t, s.x, "--fs="+missing, "--list")
		if code != exitFailure {
			t.Fatalf("--fs on a missing path exit = %d, want %d (stdout %q)", code, exitFailure, out)
		}
		if out != "" {
			t.Errorf("--fs on a missing path printed a listing:\n%s", out)
		}
		if !strings.Contains(errOut, "cannot read the filesystem root of") || !strings.Contains(errOut, "not-here") {
			t.Errorf("--fs on a missing path did not name the path it could not read: %q", errOut)
		}
	})

	t.Run("an empty value", func(t *testing.T) {
		code, out, errOut := runFrom(t, s.x, "--fs=", "--list")
		if code != exitFailure {
			t.Fatalf("--fs= exit = %d, want %d (stdout %q)", code, exitFailure, out)
		}
		if out != "" {
			t.Errorf("--fs= printed a listing of the working directory instead of refusing:\n%s", out)
		}
		if !strings.Contains(errOut, "option '--fs' requires an argument") {
			t.Errorf("--fs= did not ask for an argument: %q", errOut)
		}
	})
}

// TestListStateEmptyIsRefused is X-25 applied to the new option: an empty value is a value
// the user wrote, and it is not one of the five states. Reading it as "no filter" would
// make `--state=` list everything — the opposite of narrowing.
func TestListStateEmptyIsRefused(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--list", "--state=")
	if code != exitFailure {
		t.Fatalf("--state= exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if out != "" {
		t.Errorf("--state= listed everything instead of refusing:\n%s", out)
	}
	for _, want := range []string{"invalid argument '' for '--state'", "Valid arguments are:"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("--state= stderr does not carry %q:\n%s", want, errOut)
		}
	}
}

// TestListConflictIsAnsweredBeforeTheStageRefusal: `--list --restore` names two modes, and
// the stage refusal would be a half truth — it sends the user to wait for a later stage for
// a command line that stays wrong afterwards. The conflict is the fact about this line, so
// it is what gets printed.
func TestListConflictIsAnsweredBeforeTheStageRefusal(t *testing.T) {
	newListScratch(t)
	code, out, errOut := runFrom(t, t.TempDir(), "--list", "--restore")
	if code != exitFailure {
		t.Fatalf("--list --restore exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if out != "" {
		t.Errorf("--list --restore printed a listing:\n%s", out)
	}
	if !strings.Contains(errOut, "cannot be combined with") {
		t.Errorf("--list --restore did not report the FR-2a conflict: %q", errOut)
	}
	if strings.Contains(errOut, "not implemented") {
		t.Errorf("--list --restore answered with the stage refusal instead of the conflict: %q", errOut)
	}
}

// TestFSSelectorIsResolvedTheWayTheMoveResolves is the second half of L-4: the path in
// `--fs` is not text to match against the mount table, it is a place, and the journal's
// `src` values name places resolved by the kernel. If the two disagree, the listing answers
// about the wrong basket while still exiting 0.
//
// The fixture declares two filesystems inside the scratch directory — the scratch itself
// and a subdirectory of it, which is how the parity harness declares a filesystem at all —
// and a symbolic link from a name in the first to the second. A move of a file inside the
// second one writes records whose `src` is under the second's mount point; so the listing
// must agree that the link, followed, is the second filesystem, and must not answer about
// the first when the user walked through the link to ask about the second.
func TestFSSelectorIsResolvedTheWayTheMoveResolves(t *testing.T) {
	root := t.TempDir()
	st, err := lstatPath(root)
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	here := filepath.Join(root, "here")
	if err := os.Mkdir(here, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink("nested", link); err != nil {
		t.Fatal(err)
	}
	// Two mount points, one nested in the other, and deliberately the *same* device: the
	// selection this test is about is the one made by the mount point's path, and a fake
	// device number here would make the move refuse its own operand as cross-device — a
	// real nested mount would be a different device, but a synthetic one must not be, or
	// the fixture tests its own invention.
	writeMountTable(t,
		fmt.Sprintf("1 0 %s / %s rw,relatime - ext4 /dev/sdaA rw\n2 0 %s / %s rw,relatime - ext4 /dev/sdaB rw\n",
			devString(st.Dev), escapeMountPath(root),
			devString(st.Dev), escapeMountPath(nested)))

	// The move: a file removed from inside the nested filesystem belongs to the nested
	// basket, because the operand's directory is resolved before the mount table is read.
	writeFile(t, filepath.Join(nested, "inner.txt"))
	moveTo(t, nested, "inner.txt")
	if _, err := lstatPath(filepath.Join(nested, trashDirName, strconv.Itoa(os.Getuid()))); err != nil {
		t.Fatalf("the move did not put the basket on the nested filesystem: %v", err)
	}

	// Through the link: the same basket. Textual matching would have taken the scratch
	// root as the mount point here and reported the other basket, empty, with exit 0.
	code, out, errOut := runFrom(t, here, "--fs="+link, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--fs=<symlink> exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "inner.txt") {
		t.Errorf("--fs through a symlink did not list the basket the link reaches:\n%s", out)
	}

	// The same command with the link's *own* filesystem named: a different basket, and it
	// genuinely is empty. Both answers have to be different, or one of them is a guess.
	_, rootListing, _ := runFrom(t, here, "--fs="+root, "--list", "--all")
	if strings.Contains(rootListing, "inner.txt") {
		t.Errorf("the basket of the outer filesystem shows an object of the nested one:\n%s", rootListing)
	}

	// `.` and `..` are the kernel's to resolve, so they are legal spellings of a
	// filesystem and mean what a user reading the shell would expect.
	code, dotListing, errOut := runFrom(t, nested, "--fs=.", "--list", "--all")
	if code != exitOK {
		t.Fatalf(`--fs=. exit = %d, stderr %q`, code, errOut)
	}
	if !strings.Contains(dotListing, "inner.txt") {
		t.Errorf("--fs=. from the nested filesystem did not list it:\n%s", dotListing)
	}
	code, upListing, errOut := runFrom(t, nested, "--fs=../link", "--list", "--all")
	if code != exitOK {
		t.Fatalf(`--fs=../link exit = %d, stderr %q`, code, errOut)
	}
	if !strings.Contains(upListing, "inner.txt") {
		t.Errorf("--fs=../link did not reach the nested basket:\n%s", upListing)
	}
}

// TestFSSelectorOfAFileNamesItsFilesystem: `--fs` selects a filesystem, and a file is on
// one. A move never has this case (its operand is moved, not descended into), so the
// listing is the only place where it can go wrong — refusing a file would be the obvious
// wrong answer, and answering about the file's *name* rather than its location is the
// other one.
func TestFSSelectorOfAFileNamesItsFilesystem(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	plain := filepath.Join(s.root, "plain.txt")
	writeFile(t, plain)

	code, out, errOut := runFrom(t, s.y, "--fs="+plain, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--fs=<a file> exit = %d, want 0 (stderr %q)", code, errOut)
	}
	if !strings.Contains(out, "one.txt") {
		t.Errorf("--fs named a file on this filesystem did not list that filesystem:\n%s", out)
	}
}

// TestUnreadableWorkingDirectoryIsAnError is L-2 from the other side. The default scope is
// the working directory, so a listing that cannot read it cannot answer what it was asked —
// and an empty scope value is not neutral, because an orphan's source path is empty too:
// swallowing the failure would widen the listing to exactly the objects the scope rule
// exists to keep out, and `--fs` from a directory that no longer exists would report the
// whole basket as though it had been asked for.
//
// The state is built by removing the directory the process is standing in: getcwd(2)
// answers ENOENT for it, and this is the case a user reaches by deleting a temporary
// directory from another shell while a listing is typed in the first one.
func TestUnreadableWorkingDirectoryIsAnError(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	// An object with no record, so there is something for a broken scope to leak.
	writeFile(t, filepath.Join(s.uidDir, "handmade.bin"))

	gone := filepath.Join(s.root, "deleted")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(gone); err != nil {
		t.Fatalf("chdir %s: %v", gone, err)
	}
	// The directory itself is what goes away; the path is a literal inside this test's
	// own scratch, and removing it is the state the test is about (an empty directory the
	// test created, with nothing of the user's in it).
	if err := os.Remove(gone); err != nil {
		t.Fatalf("remove the working directory %s: %v", gone, err)
	}

	code, out, errOut := runOnce(t, "--fs="+s.root, "--list")
	if code != exitFailure {
		t.Fatalf("--list with an unreadable working directory exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if out != "" {
		t.Errorf("a listing that cannot read its scope printed one anyway:\n%s", out)
	}
	if !strings.Contains(errOut, "cannot read the working directory") {
		t.Errorf("the refusal does not name the failure: %q", errOut)
	}
	for _, leaked := range []string{"one.txt", "handmade.bin"} {
		if strings.Contains(out, leaked) {
			t.Errorf("the broken scope leaked %q into the listing", leaked)
		}
	}
	// The two ways to ask that do not need a working directory still work, so the refusal
	// is the answer to the question and not a general failure of the mode.
	code, wide, errOut := runOnce(t, "--fs="+s.root, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all with an unreadable working directory exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(wide, "one.txt") || !strings.Contains(wide, "handmade.bin") {
		t.Errorf("--all did not list the basket from an unreadable directory:\n%s", wide)
	}
}

// TestWorkingDirectoryIsTheKernelPathNotPWD is about the other half of the same rule as
// L-10, and it was missed while that rule was being written: the journal records the
// operand's directory resolved through an open descriptor, `--fs` is resolved the same way
// since L-10, and the *working directory* was taken from os.Getwd — which returns $PWD
// verbatim whenever $PWD stats to the same object as `.` (its source calls the rule a
// kludge). A shell that walked here through a symlink is exactly that case, so one command
// ended up with two answers about where the user is standing.
//
// The fixture sets $PWD by hand, because that is what makes it the case at all: Go's
// os.Chdir does not touch $PWD, so a test that only chdirs is green against the broken
// code. That is not a detail of style — the first version of this file had the symlink and
// stayed green while `--list` answered with an empty basket.
func TestWorkingDirectoryIsTheKernelPathNotPWD(t *testing.T) {
	root := t.TempDir()
	st, err := lstatPath(root)
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "nested")
	here := filepath.Join(root, "here")
	for _, d := range []string{nested, here} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink("nested", link); err != nil {
		t.Fatal(err)
	}
	writeMountTable(t,
		fmt.Sprintf("1 0 %s / %s rw,relatime - ext4 /dev/sdaA rw\n2 0 %s / %s rw,relatime - ext4 /dev/sdaB rw\n",
			devString(st.Dev), escapeMountPath(root),
			devString(st.Dev), escapeMountPath(nested)))

	writeFile(t, filepath.Join(nested, "inner.txt"))
	moveTo(t, nested, "inner.txt")

	t.Run("the scope is the resolved directory", func(t *testing.T) {
		// The user is in `nested`, having arrived through `link`. The record says the
		// object came from `<root>/nested/inner.txt`; a scope of `<root>/link` is the
		// same directory and a different string, and comparing them as strings answers
		// "nothing was removed from here" about a basket that holds the object.
		t.Setenv("PWD", link)
		code, out, errOut := runFrom(t, nested, "--list")
		if code != exitOK {
			t.Fatalf("--list exit = %d, stderr %q", code, errOut)
		}
		if !strings.Contains(out, "inner.txt") {
			t.Errorf("--list from a directory reached through a symlink lost its own object:\n%s", out)
		}
	})

	t.Run("the filesystem is the resolved one", func(t *testing.T) {
		// The same $PWD also picks the filesystem: `link` sits on the scratch root, and
		// the root has no basket at all. An empty listing of the wrong filesystem with
		// exit 0 is the failure L-4 refuses for a path that does not exist; here it would
		// arrive with no path in the command line to blame.
		t.Setenv("PWD", link)
		code, out, errOut := runFrom(t, nested, "--list", "--all")
		if code != exitOK {
			t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
		}
		if !strings.Contains(out, "inner.txt") {
			t.Errorf("--list --all read the basket of the filesystem the symlink stands on:\n%s", out)
		}
		if strings.Contains(out, filepath.Join(root, trashDirName)) {
			t.Errorf("the listing named the root's basket, not the nested one:\n%s", out)
		}
	})

	t.Run("the path the user wrote is not trusted even when it is absolute", func(t *testing.T) {
		// The mirror case: $PWD names a *different* directory that happens to exist. A
		// stale $PWD (a directory moved out from under a shell, a chroot, a `cd` in a
		// subshell that has since exited) must not widen or narrow the scope: the answer
		// comes from where the process is, not from what the environment claims.
		t.Setenv("PWD", here)
		code, out, errOut := runFrom(t, nested, "--list", "--all")
		if code != exitOK {
			t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
		}
		if !strings.Contains(out, "inner.txt") {
			t.Errorf("a $PWD pointing elsewhere changed which basket is read:\n%s", out)
		}
		if strings.Contains(out, filepath.Join(root, trashDirName)) {
			t.Errorf("a $PWD elsewhere moved the listing to another filesystem:\n%s", out)
		}
	})
}
