package main

// The two kinds of name --restore takes (FR-52, rev.35): an id is the value of the
// option, a source path is an operand. The selection itself is --path's rule (D3-20),
// so these cases are about the operand spelling: what it resolves against, what it
// selects, and what a line that tries both kinds of name answers.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRestoreByAPathOperandRestoresTheEntryFromIt is the short spelling of --path (FR-52,
// rev.35): what the user typed to trash the object is what they type to bring it back. The
// name is resolved against the working directory, so the same word works from the directory
// the object left; a relative path with a directory part and a trailing slash work too, and
// the rule for a directory is --path's (D3-20).
func TestRestoreByAPathOperandRestoresTheEntryFromIt(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	if err := os.Mkdir(filepath.Join(s.x, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.x, "sub", "two.txt"))
	moveTo(t, s.x, "one.txt", "sub/two.txt")

	// A bare name, the way it was typed into the shell.
	if code, out, errOut := runFrom(t, s.x, "--restore", "one.txt"); code != exitOK {
		t.Fatalf("--restore one.txt exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err != nil {
		t.Errorf("one.txt was not restored by its bare name: %v", err)
	}

	// A path with a directory part, relative to the working directory.
	if code, out, errOut := runFrom(t, s.root, "--restore", filepath.Join("x", "sub", "two.txt")); code != exitOK {
		t.Fatalf("--restore x/sub/two.txt exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(filepath.Join(s.x, "sub", "two.txt")); err != nil {
		t.Errorf("sub/two.txt was not restored by its relative path: %v", err)
	}

	// The absolute path is the same selection written in full.
	writeFile(t, filepath.Join(s.x, "three.txt"))
	moveTo(t, s.x, "three.txt")
	src := filepath.Join(s.x, "three.txt")
	if code, out, errOut := runFrom(t, s.root, "--restore", src); code != exitOK {
		t.Fatalf("--restore <abs> exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(src); err != nil {
		t.Errorf("three.txt was not restored by its absolute path: %v", err)
	}
}

// TestRestorePathOperandSelectsADirectory is D3-20's rule reached through the operand: a
// directory names the group of objects trashed from inside it, and only those.
func TestRestorePathOperandSelectsADirectory(t *testing.T) {
	s := newListScratch(t)
	if err := os.Mkdir(filepath.Join(s.x, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.x, "build", "a.o"))
	writeFile(t, filepath.Join(s.x, "build", "b.o"))
	writeFile(t, filepath.Join(s.x, "keep.txt"))
	moveTo(t, s.x, "build/a.o", "build/b.o", "keep.txt")

	if code, out, errOut := runFrom(t, s.x, "--restore", "build/"); code != exitOK {
		t.Fatalf("--restore build/ exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, name := range []string{"a.o", "b.o"} {
		if _, err := lstatPath(filepath.Join(s.x, "build", name)); err != nil {
			t.Errorf("build/%s was not restored: %v", name, err)
		}
	}
	if _, err := lstatPath(filepath.Join(s.x, "keep.txt")); err == nil {
		t.Error("--restore build/ restored an object outside the directory")
	}
}

// TestRestoreRefusesAnIDNextToAPathOperand is the FR-52 rule that the two kinds of name have
// their own place: an id is --restore=<id>, a source path is an operand, and a line that
// tries both is refused before anything is opened rather than guessed at.
func TestRestoreRefusesAnIDNextToAPathOperand(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--restore="+id, "one.txt")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "option --restore with an id cannot be combined with a path operand") {
		t.Errorf("stderr = %q, want the refusal of the mixed selection", errOut)
	}
	// Refused on the command line, before the basket is read: the object stays where it is.
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err == nil {
		t.Error("the refused command line still restored the object")
	}
}

// TestRestoreNamesAnOperandPathThatHasNoRecord is D3-21 through the operand spelling: the
// path named no entry, and the answer names the path as resolved rather than as typed, so
// that the user can check it against the listing.
func TestRestoreNamesAnOperandPathThatHasNoRecord(t *testing.T) {
	s := newListScratch(t)

	code, out, errOut := runFrom(t, s.x, "--restore", "absent.txt")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	want := "trash: no entry recorded from '" + filepath.Join(s.x, "absent.txt") + "'\n"
	if errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

// TestRestorePointsAnIDOperandAtTheIDSpelling is the cost of giving the two kinds of name
// their own place: the id that --list prints is no longer an operand (FR-52, rev.35). When
// the operand is exactly an id the journal holds, the refusal says where the id belongs;
// a path that merely names nothing keeps the plain line above.
func TestRestorePointsAnIDOperandAtTheIDSpelling(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")

	code, _, errOut := runFrom(t, s.x, "--restore", id)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "to restore by id, write --restore=<id>") {
		t.Errorf("stderr = %q, want the pointer to the id spelling", errOut)
	}
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err == nil {
		t.Error("the id operand restored the object instead of being refused")
	}

	// The mirror image: a path typed into the = slot could not have been an id, because an
	// id never contains a separator, and the answer says where the path belongs.
	code, _, errOut = runFrom(t, s.x, "--restore="+filepath.Join(s.x, "one.txt"))
	if code != exitFailure {
		t.Fatalf("path in the id slot exit = %d, want %d (stderr %q)", code, exitFailure, errOut)
	}
	if !strings.Contains(errOut, "write the path as an operand") {
		t.Errorf("stderr = %q, want the pointer to the operand spelling", errOut)
	}
}

// TestRestoreTakesSeveralPathOperands is the promise of the operand spelling: the list the
// shell gave to `trash` is the list `trash --restore` takes, with the same rules. Several
// paths at once, `--` before a name that would otherwise be read as an option, and an option
// after an operand (getopt permutes, as it does for a move).
func TestRestoreTakesSeveralPathOperands(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	writeFile(t, filepath.Join(s.x, "-dash.txt"))
	writeFile(t, filepath.Join(s.x, "keep.txt"))
	moveTo(t, s.x, "--", "one.txt", "-dash.txt", "keep.txt")

	if code, out, errOut := runFrom(t, s.x, "--restore", "one.txt", "--", "-dash.txt"); code != exitOK {
		t.Fatalf("--restore one.txt -- -dash.txt exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, name := range []string{"one.txt", "-dash.txt"} {
		if _, err := lstatPath(filepath.Join(s.x, name)); err != nil {
			t.Errorf("%s was not restored by the operand list: %v", name, err)
		}
	}
	if _, err := lstatPath(filepath.Join(s.x, "keep.txt")); err == nil {
		t.Error("--restore restored an operand it was not given")
	}
}

// TestRestorePathOperandDotNamesItsDirectory is the same directory rule for the two names
// the kernel resolves itself: "." and ".." name a directory, so the selection is what the
// journal says came from inside it. Joining the component as text would leave `<cwd>/.`,
// which matches no record at all.
func TestRestorePathOperandDotNamesItsDirectory(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	if err := os.Mkdir(filepath.Join(s.x, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.x, "sub", "two.txt"))
	moveTo(t, s.x, "one.txt", "sub/two.txt")

	if code, out, errOut := runFrom(t, s.x, "--restore", "."); code != exitOK {
		t.Fatalf("--restore . exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, name := range []string{"one.txt", "sub/two.txt"} {
		if _, err := lstatPath(filepath.Join(s.x, name)); err != nil {
			t.Errorf("%s was not restored by --restore .: %v", name, err)
		}
	}
}

// TestRestorePathBareNameResolvesFromTheWorkingDirectory is the --path half of the same
// resolution (rev.35): a value without a directory part means the entry from that name in
// the working directory, exactly as the operand spelling does.
func TestRestorePathBareNameResolvesFromTheWorkingDirectory(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	if code, out, errOut := runFrom(t, s.x, "--restore", "--path=one.txt"); code != exitOK {
		t.Fatalf("--restore --path=one.txt exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(filepath.Join(s.x, "one.txt")); err != nil {
		t.Errorf("--path=one.txt did not restore the entry: %v", err)
	}
}

// TestRestoreByARelativePathWhoseParentIsGone is the other half of "the record holds an
// absolute path" (FR-41, FR-52): the parent the operand names may have been removed after
// the object was trashed, so the kernel cannot resolve the path any more. The filter is
// then put against the working directory as text — with --to the destination is the
// user's, and the selection is the only thing that has to be right. Leaving the typed
// text made the operand name nothing at all, even though the record was one `--to` away
// from being honoured (FR-52, FR-53).
func TestRestoreByARelativePathWhoseParentIsGone(t *testing.T) {
	s := newListScratch(t)
	dir := filepath.Join(s.x, "sub")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "notes.txt"))
	moveTo(t, dir, "notes.txt")
	// moveTo leaves the process in dir; step out before removing it, or every later
	// getwd in the test fails with ENOENT.
	if err := os.Chdir(s.x); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatalf("remove %s: %v", dir, err)
	}
	dest := filepath.Join(s.y, "out")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runFrom(t, s.x, "--restore", "sub/notes.txt", "--to="+dest)
	if code != exitOK {
		t.Fatalf("--restore sub/notes.txt --to exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := lstatPath(filepath.Join(dest, "notes.txt")); err != nil {
		t.Errorf("the object did not reach --to: %v", err)
	}

	// The textual answer is only for plain components. A ".." in a path the kernel can no
	// longer resolve is left as written: cleaning it lexically is how a component that has
	// become a symbolic link since would name an object the typed path does not denote.
	code, out, errOut = runFrom(t, s.x, "--restore", "sub/../sub/notes.txt", "--to="+dest)
	if code != exitFailure {
		t.Errorf("--restore sub/../sub/notes.txt exit = %d, want %d (stdout %q, stderr %q)",
			code, exitFailure, out, errOut)
	}
	if want := "no entry recorded from 'sub/../sub/notes.txt'"; !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

// TestRestoreSecondRunByOperandSaysItWasAlreadyRestored is D3-21 through the operand: the
// path is a concrete name, and the second run answers that everything recorded from it has
// already come back rather than succeeding in silence.
func TestRestoreSecondRunByOperandSaysItWasAlreadyRestored(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	if code, _, errOut := runFrom(t, s.x, "--restore", "one.txt"); code != exitOK {
		t.Fatalf("first restore exit = %d (stderr %q)", code, errOut)
	}

	code, _, errOut := runFrom(t, s.x, "--restore", "one.txt")
	if code != exitFailure {
		t.Errorf("second restore exit = %d, want %d", code, exitFailure)
	}
	want := "every entry recorded from '" + filepath.Join(s.x, "one.txt") + "' has already been restored"
	if !strings.Contains(errOut, want) {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}
