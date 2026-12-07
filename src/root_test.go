package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

// The tests of FR-4: the '/' failsafe, --preserve-root=all, and the boundary with FR-23
// that X-26 records. Two of them name real paths of the machine ('/' and a mount point).
// They are read-only in the way the tests of 1c1 naming /proc and a filesystem root are read-only,
// with one guarantee that does not depend on the check under test: an operand that is a
// filesystem root is refused by FR-23 before a basket is opened and before any rename, so
// a broken failsafe or a broken =all check cannot write anywhere near those paths — it can
// only print the wrong line, which is what the test is looking at.

// runRemovedStrings runs one invocation against the given streams and returns the exit
// code with the two streams. It is the level AC-7 is written at: the whole answer, the way
// the user sees it.
func runRemovedStrings(argv []string, stdin string) (int, string, string) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	code := run(argv, strings.NewReader(stdin), out, errOut)
	return code, out.String(), errOut.String()
}

func TestSlashDevInoIsTheRootDirectory(t *testing.T) {
	di, err := slashDevIno()
	if err != nil {
		t.Fatal(err)
	}
	st, err := lstatPath("/")
	if err != nil {
		t.Fatal(err)
	}
	if di.dev != st.Dev || di.ino != st.Ino {
		t.Errorf("slashDevIno = %+v, want %+v", di, st)
	}
}

// TestFailsafePairTextIsThePairOfGnulib pins the two lines byte for byte, including the
// (same as '/') form. The suffix is decided by the text of the operand, which is what rm
// does, and the spelling that shows it is `//`: it resolves to '/' and is not '/'.
func TestFailsafePairTextIsThePairOfGnulib(t *testing.T) {
	literal := strings.Join(newPreserveRootRefusal("/").diagnostics(), "\n")
	want := "it is dangerous to operate recursively on '/'\n" +
		"use --no-preserve-root to override this failsafe"
	if literal != want {
		t.Errorf("the pair for '/':\n got %q\nwant %q", literal, want)
	}

	alias := strings.Join(newPreserveRootRefusal("//").diagnostics(), "\n")
	wantAlias := "it is dangerous to operate recursively on '//' (same as '/')\n" +
		"use --no-preserve-root to override this failsafe"
	if alias != wantAlias {
		t.Errorf("the pair for an operand that is not literally '/':\n got %q\nwant %q", alias, wantAlias)
	}
}

// TestErrorLinesOfTheFailsafePairCarriesBoth is why the pair is a list of lines and not one
// message with a newline: every diagnostic carries the program name (FR-6), and a loop that
// prints err.Error() would print the second line without it.
func TestErrorLinesOfTheFailsafePairCarriesBoth(t *testing.T) {
	var err error = newPreserveRootRefusal("/")
	lines := errorLines(err)
	if len(lines) != 2 {
		t.Fatalf("errorLines printed %d line(s) %q, want 2", len(lines), lines)
	}
	if err.Error() != lines[0] {
		t.Errorf("Error() = %q, want the first line %q", err.Error(), lines[0])
	}
}

// TestRecursiveRootOperandGetsTheFailsafe is AC-7's first clause.
func TestRecursiveRootOperandGetsTheFailsafe(t *testing.T) {
	code, out, errOut := runRemovedStrings([]string{"-r", "/"}, "")
	want := "trash: it is dangerous to operate recursively on '/'\n" +
		"trash: use --no-preserve-root to override this failsafe\n"
	if errOut != want {
		t.Errorf("stderr =\n%s\nwant:\n%s", errOut, want)
	}
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing", out)
	}
}

// TestNoPreserveRootKeepsTheRefusalOfFR23 is the boundary X-26: the flag is accepted and
// has no effect (D-13), and because it switches nothing off here it does not print the
// line that offers to switch a failsafe off. The operand is still refused, by FR-23.
func TestNoPreserveRootKeepsTheRefusalOfFR23(t *testing.T) {
	for _, argv := range [][]string{
		{"--no-preserve-root", "-r", "/"},
		{"--preserve-root", "--no-preserve-root", "-r", "/"},
	} {
		code, _, errOut := runRemovedStrings(argv, "")
		want := "trash: cannot move '/': filesystem root\n"
		if errOut != want {
			t.Errorf("%v: stderr = %q, want %q", argv, errOut, want)
		}
		if code != exitFailure {
			t.Errorf("%v: exit = %d, want %d", argv, code, exitFailure)
		}
	}
}

// TestRootWithoutRecursiveIsNotTheFailsafesCase: rm answers `Is a directory` here and never
// reaches its own failsafe (the non-recursive branch of its directory case returns first).
// The refusal of FR-23 is ours in both cases, which is the difference X-26 records; what
// this test pins is that the pair does not appear without -r.
//
// The operands are '/' spellings only. A section root is refused by FR-23 before a basket
// is opened, so nothing here can reach a rename; an ordinary directory of the machine
// cannot be used, because a recursive run over one is a real move — the first version of
// this test named /srv for the -d case, and only the nested mount of the repository saved
// it from moving that directory (finding 1 of the 2d review).
func TestRootWithoutRecursiveIsNotTheFailsafesCase(t *testing.T) {
	for _, argv := range [][]string{{"/"}, {"-d", "/"}} {
		code, _, errOut := runRemovedStrings(argv, "")
		if strings.Contains(errOut, "dangerous to operate recursively") {
			t.Errorf("%v: the failsafe pair printed without it being the recursive case: %q", argv, errOut)
		}
		want := "trash: cannot move '/': filesystem root\n"
		if errOut != want {
			t.Errorf("%v: stderr = %q, want %q", argv, errOut, want)
		}
		if code != exitFailure {
			t.Errorf("%v: exit = %d, want %d", argv, code, exitFailure)
		}
	}

	// The same absence of a pair in a run where the protected root is a scratch directory:
	// the -d shape, which is the one /srv was supposed to cover.
	dir := t.TempDir()
	st, err := lstatPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	pol := checkPolicy{slash: &devIno{dev: st.Dev, ino: st.Ino}} // no -r, and -d is not a check-level option
	ref, err := checkOperand(dir, newFSView(), pol)
	if err != nil {
		t.Errorf("without -r the failsafe must not answer: %v", err)
	}
	ref.close()
}

// TestFailsafeIsDecidedByDeviceAndInodeNotByText cannot be run against '/' with an alias
// spelling without a bind mount, which is root-only and belongs to stage 4. The mechanism is
// therefore tested with a scratch directory standing in for the root: the operand that is
// the directory gets the pair, and a directory inside it does not.
func TestFailsafeIsDecidedByDeviceAndInodeNotByText(t *testing.T) {
	dir := t.TempDir()
	inner := dir + "/inner"
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	// The scratch directory stands in for the root the policy protects. The point of the
	// test is that the identity decides, so nothing here compares a path with "/".
	st, err := lstatPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	pol := checkPolicy{recursive: true, slash: &devIno{dev: st.Dev, ino: st.Ino}}

	for _, tc := range []struct {
		operand string
		wantRef bool
	}{
		{dir, true},
		{inner, false},
	} {
		ref, err := checkOperand(tc.operand, newFSView(), pol)
		if !tc.wantRef {
			if err != nil {
				t.Errorf("%s: %v, want no failsafe refusal", tc.operand, err)
			}
			ref.close()
			continue
		}
		var rr *rootRefusal
		if !errors.As(err, &rr) {
			t.Errorf("%s: error = %v, want the failsafe pair", tc.operand, err)
			continue
		}
		if !strings.Contains(rr.diagnostics()[0], "(same as '/')") {
			t.Errorf("%s: %q, want the (same as '/') form", tc.operand, rr.diagnostics()[0])
		}
	}
}

// TestFailsafeNeedsRecursiveAndPreserveRoot pins the two conditions that leave
// checkPolicy.slash nil: without either one there is no failsafe, so an operand that is the
// root of the policy gets no pair.
func TestFailsafeNeedsRecursiveAndPreserveRoot(t *testing.T) {
	dir := t.TempDir()
	st, err := lstatPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The policy is pointed at the scratch directory itself, so the only reason left for
	// the failsafe not to answer is one of the two conditions: no -r, or --no-preserve-root
	// (which is what leaves checkPolicy.slash nil, see enableRootFailsafe).
	own := devIno{dev: st.Dev, ino: st.Ino}

	ref, err := checkOperand(dir, newFSView(), checkPolicy{slash: &own})
	if err != nil {
		t.Fatalf("without -r the failsafe must not answer: %v", err)
	}
	ref.close()

	ref, err = checkOperand(dir, newFSView(), checkPolicy{recursive: true})
	if err != nil {
		t.Fatalf("with a nil slash the failsafe must not answer: %v", err)
	}
	ref.close()

	// The same operand with both conditions on: the answer is the pair.
	_, err = checkOperand(dir, newFSView(), checkPolicy{recursive: true, slash: &own})
	var rr *rootRefusal
	if !errors.As(err, &rr) {
		t.Fatalf("error = %v, want the failsafe pair", err)
	}
}

// TestPreserveRootArgumentIsRefusedWithoutTryHelp is the corpus case preserve-root-bad-arg
// at unit level: one line, quoted value, and no try-help line — rm prints this with
// error(EXIT_FAILURE, 0, ...), which never reaches usage().
func TestPreserveRootArgumentIsRefusedWithoutTryHelp(t *testing.T) {
	for _, tc := range []struct{ argv, want string }{
		{"nope", "trash: unrecognized --preserve-root argument: 'nope'\n"},
		{"", "trash: unrecognized --preserve-root argument: ''\n"},
		{"ALL", "trash: unrecognized --preserve-root argument: 'ALL'\n"},
		{"all=x", "trash: unrecognized --preserve-root argument: 'all=x'\n"},
	} {
		code, out, errOut := runRemovedStrings([]string{"--preserve-root=" + tc.argv, "f"}, "")
		if errOut != tc.want {
			t.Errorf("--preserve-root=%s: stderr = %q, want %q", tc.argv, errOut, tc.want)
		}
		if code != exitFailure {
			t.Errorf("--preserve-root=%s: exit = %d, want %d", tc.argv, code, exitFailure)
		}
		if out != "" {
			t.Errorf("--preserve-root=%s: stdout = %q, want nothing", tc.argv, out)
		}
	}
}

// TestPreserveRootRefusalDoesNotOpenABasket: the refusal happens while the arguments are
// still being read, so nothing about the filesystem has been consulted yet.
func TestPreserveRootRefusalDoesNotReachTheOperand(t *testing.T) {
	dir := t.TempDir()
	code, _, errOut := runRemovedStrings([]string{"--preserve-root=nope", dir + "/f"}, "")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if strings.Contains(errOut, "f'") {
		t.Errorf("the operand must not be mentioned by an argument refusal: %q", errOut)
	}
}
