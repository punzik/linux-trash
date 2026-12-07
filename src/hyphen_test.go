package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestLeadingHyphenHint is AC-26's second half and FR-7's diagnose_leading_hyphen: a
// parse error whose arguments are also files says so, in a line between the error and the
// try-help line. Every case was run through rm 9.11 on this machine first; the wanted text
// is what rm prints, except where hyphen.go documents a deliberate difference.
func TestLeadingHyphenHint(t *testing.T) {
	const (
		tryHelpLine  = "Try 'trash --help' for more information."
		unrecognized = "trash: unrecognized option '--bogus'"
	)

	tests := []struct {
		name string
		// files, dirs and links are created in the working directory before the
		// command line runs. A link may point at nothing.
		files []string
		dirs  []string
		links map[string]string
		argv  []string
		// want is the whole stderr, compared exactly.
		want string
	}{
		{
			name:  "long option, file present",
			files: []string{"-foo"},
			argv:  []string{"--bogus", "-foo"},
			want: unrecognized + "\n" +
				"Try 'trash ./-foo' to remove the file '-foo'.\n" +
				tryHelpLine + "\n",
		},
		{
			// The file has to be among the arguments: `trash --bogus` in a directory
			// that happens to contain `-foo` has nothing to suggest (rm behaves the same).
			name:  "a file that is not an argument is not a candidate",
			files: []string{"-foo"},
			argv:  []string{"--bogus"},
			want:  unrecognized + "\n" + tryHelpLine + "\n",
		},
		{
			name:  "short option, file present",
			files: []string{"-foo"},
			argv:  []string{"-z", "-foo"},
			want: "trash: invalid option -- 'z'\n" +
				"Try 'trash ./-foo' to remove the file '-foo'.\n" +
				tryHelpLine + "\n",
		},
		{
			// rm 9.11: the hint follows every parse error, not only an unknown option.
			name:  "option that refuses an argument",
			files: []string{"-bar"},
			argv:  []string{"--verbose=1", "-bar"},
			want: "trash: option '--verbose' doesn't allow an argument\n" +
				"Try 'trash ./-bar' to remove the file '-bar'.\n" +
				tryHelpLine + "\n",
		},
		{
			name:  "first candidate in argv order wins",
			files: []string{"-bar", "-qux"},
			argv:  []string{"-zz", "-bar", "-qux"},
			want: "trash: invalid option -- 'z'\n" +
				"Try 'trash ./-bar' to remove the file '-bar'.\n" +
				tryHelpLine + "\n",
		},
		{
			// A candidate before the failing option is still found: this is a hint
			// about what was typed, not a re-parse of what the program meant.
			name:  "candidate before the failing option",
			files: []string{"-bar"},
			argv:  []string{"-bar", "-zz"},
			want: "trash: invalid option -- 'b'\n" +
				"Try 'trash ./-bar' to remove the file '-bar'.\n" +
				tryHelpLine + "\n",
		},
		{
			name:  "candidate after the end-of-options marker",
			files: []string{"-foo"},
			argv:  []string{"--bogus", "--", "-foo"},
			want: unrecognized + "\n" +
				"Try 'trash ./-foo' to remove the file '-foo'.\n" +
				tryHelpLine + "\n",
		},
		{
			name:  "candidate after an operand",
			files: []string{"-foo"},
			argv:  []string{"--bogus", "zzz", "-foo"},
			want: unrecognized + "\n" +
				"Try 'trash ./-foo' to remove the file '-foo'.\n" +
				tryHelpLine + "\n",
		},
		{
			name: "no candidate, nothing to suggest",
			argv: []string{"--bogus"},
			want: unrecognized + "\n" + tryHelpLine + "\n",
		},
		{
			// The argument is tested as typed: rm does not cut at '=' here either, so a
			// file named '--opt' is not what '--opt=1' asked about.
			name:  "equals is not cut",
			files: []string{"--opt"},
			argv:  []string{"--opt=1"},
			want:  "trash: unrecognized option '--opt=1'\n" + tryHelpLine + "\n",
		},
		{
			name:  "a bare dash is not a candidate",
			files: []string{"-"},
			argv:  []string{"--bogus", "-"},
			want:  unrecognized + "\n" + tryHelpLine + "\n",
		},
		{
			name:  "a name not starting with a dash is not a candidate",
			files: []string{"-foo"},
			argv:  []string{"--bogus", "./-foo"},
			want:  unrecognized + "\n" + tryHelpLine + "\n",
		},
		{
			name: "a directory counts",
			dirs: []string{"-dir"},
			argv: []string{"--bogus", "-dir"},
			want: unrecognized + "\n" +
				"Try 'trash ./-dir' to remove the file '-dir'.\n" +
				tryHelpLine + "\n",
		},
		{
			name:  "a dangling symlink counts",
			links: map[string]string{"-link": "nowhere"},
			argv:  []string{"--bogus", "-link"},
			want: unrecognized + "\n" +
				"Try 'trash ./-link' to remove the file '-link'.\n" +
				tryHelpLine + "\n",
		},
		{
			// A name that needs quoting. Both halves are rm's rendering, measured against
			// rm 9.11 on this machine: GNU re-quotes the command word, and so do we — the
			// unquoted form would name two files (`./-a` and `b`) instead of one.
			name:  "name with a quote",
			files: []string{"-a'b"},
			argv:  []string{"--bogus", "-a'b"},
			want: unrecognized + "\n" +
				`Try 'trash ./"-a'b"' to remove the file "-a'b".` + "\n" +
				tryHelpLine + "\n",
		},
		{
			// rm: Try 'rm ./'-a b'' to remove the file '-a b'.
			name:  "name with a space",
			files: []string{"-a b"},
			argv:  []string{"--bogus", "-a b"},
			want: unrecognized + "\n" +
				`Try 'trash ./'-a b'' to remove the file '-a b'.` + "\n" +
				tryHelpLine + "\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, d := range tc.dirs {
				if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for name, target := range tc.links {
				if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(dir)

			code, out, errOut := runOnce(t, tc.argv...)
			if code != exitFailure {
				t.Errorf("exit = %d, want %d", code, exitFailure)
			}
			if out != "" {
				t.Errorf("stdout = %q, want empty", out)
			}
			if errOut != tc.want {
				t.Errorf("stderr =\n%s\nwant:\n%s", errOut, tc.want)
			}
		})
	}
}

// TestMissingOperandHasNoHint pins that the hint belongs to parse errors. A missing
// operand prints the try-help line too, but rm does not diagnose files there, and the
// corpus pins its two-line answer.
func TestMissingOperandHasNoHint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "-v"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	code, out, errOut := runOnce(t, "-v")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	want := "trash: missing operand\n" + tryHelp + "\n"
	if errOut != want {
		t.Errorf("stderr =\n%s\nwant:\n%s", errOut, want)
	}
}

// TestNotImplementedHasNoHint keeps the stage refusal as it is: it is not a usage error,
// so it prints neither try-help nor hint. Advertising a file as the way out of a mode this
// build does not have would be worse than silence.
func TestNotImplementedHasNoHint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "-foo"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	// The option has to be one this build refuses. It used to be -I, then --dry-run,
	// --purge, --fsck — each built by the substage after; 3e built --init, the last one,
	// so the refused option is held pending for the test (D3-46): what decides the
	// absence of the hint is that the refusal is not about an option name, not which
	// option it is.
	// The file name goes after -- because the point of the run is the refusal, not the
	// option scan: bare `-foo` would parse as -f -o -o, and `invalid option -- 'o'` is a
	// getopt error, which is exactly the class that *does* get the hint.
	holdOptionPending(t, "--init")
	code, out, errOut := runOnce(t, "--init", "--", "-foo")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if !strings.HasPrefix(errOut, "trash: not implemented at this build stage") {
		t.Errorf("stderr = %q, want the stage refusal", errOut)
	}
	if strings.Contains(errOut, "to remove the file") {
		t.Errorf("stderr = %q, want no hint on the not-implemented refusal", errOut)
	}
}

// TestHintIsSilentOnSuccess is the other half of the rule: a command line that parses must
// not look at the working directory for a hint at all, so a file named like an option
// changes nothing about a successful run.
func TestHintIsSilentOnSuccess(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"-foo", "--version", "-v"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)

	code, out, errOut := runOnce(t, "--version")
	if code != exitOK {
		t.Errorf("exit = %d, want %d (stderr: %s)", code, exitOK, errOut)
	}
	if !strings.HasPrefix(out, "trash (linux-trash) ") {
		t.Errorf("stdout = %q, want the version line", out)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want empty: the diagnosis belongs to the error path only", errOut)
	}
}

// TestLeadingHyphenHintSuggestionNamesTheFile holds the hint to the only property that
// has consequences: the command it suggests, pasted into a shell, refers to exactly the
// operand it names. Wording can differ from rm — the exact bytes are recorded in §11 —
// but a suggestion that parses into *two* arguments, or into a different name, would tell
// the user to remove files they did not name. That is a data bug, not a text bug, and it
// is what an unquoted command word used to do: for `-a b` the suggestion was
// `Try 'trash ./-a b'`, which names ./-a and b.
//
// bash is the parser here, because the question is what a shell does with the bytes.
func TestLeadingHyphenHintSuggestionNamesTheFile(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not available to parse the suggestion")
	}

	const (
		prefix = "Try 'trash ./"
		suffix = "' to remove the file "
	)

	names := []string{
		"-foo", "--opt=1", "-a b", "-a'b", `-a"b`, "-a$b", "-a=b", "-a*b", "-a;b",
		"-a=b'c", "-a'b\"c", "-a\tb", "-a\nb", "-" + "'", "-" + `"`, "-'" + `"`,
		"-a$'b", "-a`b", "-a\\b", "-a{}b", "-a~b", "-a#b",
	}

	for _, name := range names {
		t.Run(fmt.Sprintf("name %q", name), func(t *testing.T) {
			dir := t.TempDir()
			testBasketOverride(t, dir, "trash-hintshell")
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)

			code, _, errOut := runOnce(t, "--bogus", name)
			if code != exitFailure {
				t.Fatalf("exit = %d, want %d", code, exitFailure)
			}
			i := strings.Index(errOut, prefix)
			j := strings.LastIndex(errOut, suffix)
			if i < 0 || j < 0 || j < i+len(prefix) {
				t.Fatalf("no hint in %q", errOut)
			}
			word := "./" + errOut[i+len(prefix):j]

			// eval re-parses the bytes the way a pasted command would. The sentinel
			// keeps $# at 2 when the suggestion is one word, and 3 when it split.
			out, err := exec.Command(bash, "-c",
				`eval set -- "$1" "$2"; printf '%s|%s' "$#" "$1"`,
				"_", word, "SENTINEL").CombinedOutput()
			if err != nil {
				t.Fatalf("bash: %v (%s)", err, out)
			}
			want := "2|./" + name
			if string(out) != want {
				t.Errorf("the suggestion %q parses as %q, want %q", word, out, want)
			}
			// And the named file is still there: the suggestion pointed at it, not
			// through it.
			if _, err := lstatPath(name); err != nil {
				t.Errorf("%s is not in place after the run: %v", name, err)
			}
		})
	}
}
