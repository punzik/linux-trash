package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The interactive options of 2c: `--interactive[=WHEN]`, the three fields each occurrence
// moves, the strict reading of WHEN, and the one-time question of `-I`.
//
// The measurements these tests restate are in docs/stage2.md §1 and the 2c block of §3, all
// taken from rm 9.11 on this machine. Where a test disagrees with rm it says so and names
// the row of §11 that allows it; where it agrees, the comment names the measurement, because
// a rule this fine-grained has to be traceable to the run of rm that produced it.

func TestInteractiveWhenSetsTheThreeFields(t *testing.T) {
	// The table of docs/stage2.md §2.3, which is rm.c's own list of what each option
	// assigns. A field left out of an option's row is a field that option does not
	// touch, and the two rows where that matters (`-f` before `--interactive=never`,
	// `--interactive=never` before `-f`) are the ones an implementation that collapsed
	// the three fields into one mode would get wrong.
	for _, tc := range []struct {
		argv        []string
		interactive interactiveMode
		promptOnce  bool
		ignore      *bool // nil: this option must leave the field alone
	}{
		{[]string{"-f"}, interactiveNever, false, boolPtr(true)},
		{[]string{"-i"}, interactiveAlways, false, boolPtr(false)},
		{[]string{"-I"}, interactiveDefault, true, boolPtr(false)},
		{[]string{"--interactive"}, interactiveAlways, false, boolPtr(false)},
		{[]string{"--interactive=never"}, interactiveNever, false, nil},
		{[]string{"--interactive=no"}, interactiveNever, false, nil},
		{[]string{"--interactive=none"}, interactiveNever, false, nil},
		{[]string{"--interactive=once"}, interactiveDefault, true, boolPtr(false)},
		{[]string{"--interactive=always"}, interactiveAlways, false, boolPtr(false)},
		{[]string{"--interactive=yes"}, interactiveAlways, false, boolPtr(false)},
	} {
		o, err := parseArgs(tc.argv)
		if err != nil {
			t.Errorf("parseArgs(%v): %v", tc.argv, err)
			continue
		}
		if o.interactive != tc.interactive {
			t.Errorf("%v: interactive = %v, want %v", tc.argv, o.interactive, tc.interactive)
		}
		if o.promptOnce != tc.promptOnce {
			t.Errorf("%v: promptOnce = %v, want %v", tc.argv, o.promptOnce, tc.promptOnce)
		}
		if tc.ignore != nil && o.ignoreMissingFiles != *tc.ignore {
			t.Errorf("%v: ignoreMissingFiles = %v, want %v", tc.argv, o.ignoreMissingFiles, *tc.ignore)
		}
	}
}

func TestInteractiveNeverLeavesIgnoreMissingAlone(t *testing.T) {
	// The one field `--interactive=never` does not move. Measured: `rm --interactive=never
	// missing` prints cannot-remove and exits 1, while `rm -f missing` says nothing and
	// exits 0 — so the mode and the missing-operand promise are separate, and an option
	// that sets the mode must not quietly make the promise.
	code, _, errOut := runOnce(t, "--interactive=never", "definitely-absent")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(errOut, "No such file or directory") {
		t.Errorf("stderr = %q, want the missing operand reported", errOut)
	}

	code, _, errOut = runOnce(t, "-f", "definitely-absent")
	if code != exitOK || errOut != "" {
		t.Errorf("-f: exit = %d, stderr = %q, want 0 and nothing (AC-5)", code, errOut)
	}

	// `-I` also clears the field, so `-I` after `-f` takes back the promise.
	o, err := parseArgs([]string{"-f", "-I"})
	if err != nil {
		t.Fatal(err)
	}
	if o.ignoreMissingFiles {
		t.Error("-f -I: ignoreMissingFiles is still set; rm's -I assigns it false")
	}
}

func TestInteractiveWhenIsMatchedWhole(t *testing.T) {
	// X-25 extended to option values: the six names are matched whole, and an
	// abbreviation refuses. rm runs the value through argmatch and accepts every
	// unambiguous prefix — measured on this machine: `--interactive=a` asks the -i
	// question, `--interactive=n` means never, `--interactive=o` means once. The user's
	// decision for long option names was "write it out", and stage 2 applies the same
	// rule to values so that the program has one rule instead of two.
	for _, argv := range [][]string{
		{"--interactive=a"}, {"--interactive=al"}, {"--interactive=n"}, {"--interactive=ne"},
		{"--interactive=o"}, {"--interactive=s"}, {"--interactive=y"},
		{"--interactive=sometimes"}, {"--interactive=NEVER"}, {"--interactive= never"},
		{"--interactive=never "}, {"--interactive=never,always"},
	} {
		o, err := parseArgs(argv)
		if err == nil {
			t.Errorf("parseArgs(%v) = %+v, want a refusal: an abbreviation is not a name (X-25)",
				argv, o)
			continue
		}
		var am *argmatchError
		if !errors.As(err, &am) {
			t.Errorf("parseArgs(%v) = %v, want an argmatchError", argv, err)
			continue
		}
		if am.kind != "invalid" {
			t.Errorf("parseArgs(%v): kind = %q, want invalid", argv, am.kind)
		}
	}
}

func TestInteractiveEmptyValueIsAmbiguous(t *testing.T) {
	// `--interactive=` is a value that was written, so it is not the bare option. rm
	// reports it as ambiguous, because argmatch finds every name matching an empty
	// prefix. Ours is a strict match and has nothing to be ambiguous about; the word is
	// kept anyway, and the reason is in setInteractive: an empty value is not an
	// abbreviation, so the strict rule does not put us in a position where "ambiguous"
	// would describe the wrong thing, and matching the golden bytes costs nothing else.
	o, err := parseArgs([]string{"--interactive="})
	if o != nil {
		t.Errorf("parseArgs(--interactive=) = %+v, want a refusal", o)
	}
	var am *argmatchError
	if !errors.As(err, &am) {
		t.Fatalf("parseArgs(--interactive=) = %v, want an argmatchError", err)
	}
	if am.kind != "ambiguous" {
		t.Errorf("kind = %q, want ambiguous", am.kind)
	}
	if want := "ambiguous argument '' for '--interactive'"; am.Error() != want {
		t.Errorf("Error() = %q, want %q", am.Error(), want)
	}
}

func TestInteractiveValueRefusalIsTheGoldenBytes(t *testing.T) {
	// The whole shape of the refusal, byte for byte against the corpus record of
	// interactive-bad-when: message, three lines of accepted values, try-help, exit 1.
	// The corpus compares the same thing through R-name; this pins it without the rule,
	// so the rule cannot be what makes the text right.
	const wantTail = `Valid arguments are:
  - 'never', 'no', 'none'
  - 'once'
  - 'always', 'yes'
Try 'trash --help' for more information.
`
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runOnce(t, "--interactive=sometimes", f)
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty: the refusal is a diagnostic", out)
	}
	want := "trash: invalid argument 'sometimes' for '--interactive'\n" + wantTail
	if errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if _, err := lstatPath(f); err != nil {
		t.Errorf("the operand was moved although the options refused: %v", err)
	}
}

func TestValueRefusalCarriesNoHyphenHintButOptionErrorsDo(t *testing.T) {
	// The hint belongs to the errors getopt raises about a *name*, not to the ones
	// argmatch raises about a *value*. Measured with a file named -foo present:
	//
	//	rm --interactive=bad -foo  -> message, value list, try-help   (no hint)
	//	rm --recursive=1 -foo      -> message, hint, try-help
	//
	// The control half of this test is the second row: without it, a build that never
	// printed the hint would pass the first half for the wrong reason.
	dir := t.TempDir()
	for _, name := range []string{"-foo", "f"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)

	code, _, errOut := runOnce(t, "--interactive=bad", "-foo")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if strings.Contains(errOut, "to remove the file") {
		t.Errorf("stderr = %q, want no leading-hyphen hint on a refused value", errOut)
	}
	if !strings.Contains(errOut, tryHelp) {
		t.Errorf("stderr = %q, want the try-help line after the value list", errOut)
	}

	_, _, errOut = runOnce(t, "--recursive=1", "-foo")
	if !strings.Contains(errOut, "Try 'trash ./-foo' to remove the file '-foo'.") {
		t.Errorf("stderr = %q, want the hint on an option that refuses an argument", errOut)
	}
}

func TestInteractiveOptionsDecideFieldByField(t *testing.T) {
	// FR-3, the last occurrence wins — but per field, which is what rm's parser does and
	// what the measurements in docs/stage2.md §3 pin. A single "interactive mode" field
	// with last-wins would get every second row of this table wrong.
	for _, tc := range []struct {
		argv       []string
		wantOnce   bool
		wantIgnore bool
		askEvery   bool
	}{
		{[]string{"-I", "-f"}, false, true, false},
		{[]string{"-f", "-I"}, true, false, false},
		{[]string{"-I", "--interactive=never"}, false, false, false},
		{[]string{"--interactive=never", "-I"}, true, false, false},
		{[]string{"-I", "-i"}, false, false, true},
		{[]string{"-i", "-I"}, true, false, false},
		{[]string{"--interactive=once", "-f"}, false, true, false},
		{[]string{"-f", "--interactive=once"}, true, false, false},
		// `-f` and `--interactive` are the two options that both reach
		// ignore_missing_files, and only `-f` and `--interactive=never` leave it set: every
		// other WHEN clears it (rm.c: `x.ignore_missing_files = false` in the once/always
		// branches, nothing in the never branch). Measured against rm on a missing operand —
		// the run-level test below re-runs the same combinations where a field only shows up
		// in the exit code.
		{[]string{"-f", "--interactive=never"}, false, true, false},
		{[]string{"--interactive=never", "-f"}, false, true, false},
		{[]string{"-f", "--interactive=always"}, false, false, true},
		{[]string{"-f", "--interactive"}, false, false, true},
		{[]string{"--interactive", "-f"}, false, true, false},
		{[]string{"--interactive=once", "-f", "-I"}, true, false, false},
	} {
		o, err := parseArgs(tc.argv)
		if err != nil {
			t.Errorf("parseArgs(%v): %v", tc.argv, err)
			continue
		}
		if o.promptOnce != tc.wantOnce {
			t.Errorf("%v: promptOnce = %v, want %v", tc.argv, o.promptOnce, tc.wantOnce)
		}
		if o.ignoreMissingFiles != tc.wantIgnore {
			t.Errorf("%v: ignoreMissingFiles = %v, want %v", tc.argv, o.ignoreMissingFiles, tc.wantIgnore)
		}
		if got := o.interactive == interactiveAlways; got != tc.askEvery {
			t.Errorf("%v: ask-about-every-object = %v, want %v", tc.argv, got, tc.askEvery)
		}
	}
}

func TestOnceQuestionText(t *testing.T) {
	// FR-12's -I wording. rm prints the plural the count selects and appends the
	// recursive clause; there is no "(s)" placeholder to print (rev.18).
	for _, tc := range []struct {
		count     int
		recursive bool
		want      string
	}{
		{1, false, "remove 1 argument"},
		{2, false, "remove 2 arguments"},
		{4, false, "remove 4 arguments"},
		{1, true, "remove 1 argument recursively"},
		{4, true, "remove 4 arguments recursively"},
	} {
		if got := onceQuestion(tc.count, tc.recursive); got != tc.want {
			t.Errorf("onceQuestion(%d, %v) = %q, want %q", tc.count, tc.recursive, got, tc.want)
		}
	}
}

func boolPtr(b bool) *bool { return &b }

func TestIgnoreMissingFilesIsWhereFAndInteractiveMeet(t *testing.T) {
	// The field ignore_missing_files has exactly one user-visible symptom: what a missing
	// operand costs. The field-by-field table above reads the parser; this reads the exit
	// code, because a build that merged the three fields into one would satisfy the parser
	// table by accident and still answer the user wrongly here.
	//
	// Measured against rm 9.11 on the same argv, stdin /dev/null (docs/stage2.md §3): only
	// `-f` and `--interactive=never` keep the run silent with exit 0. `--interactive`
	// without a value means `always` and clears the promise, so `-f --interactive missing`
	// fails; `-I` clears it too, and order decides — `-f -I missing` fails, `-I -f missing`
	// is silent. Nothing is asked about an operand that is not there, so the answer stream
	// stays empty in every row.
	const missing = "absent-file"
	const wantErr = "trash: cannot move 'absent-file': No such file or directory\n"
	for _, tc := range []struct {
		argv     []string
		wantCode int
		wantErr  string
	}{
		{[]string{"-f", "--interactive=never"}, exitOK, ""},
		{[]string{"--interactive=never", "-f"}, exitOK, ""},
		{[]string{"-f", "--interactive"}, exitFailure, wantErr},
		{[]string{"-f", "--interactive=always"}, exitFailure, wantErr},
		{[]string{"-f", "--interactive=once"}, exitFailure, wantErr},
		{[]string{"--interactive", "-f"}, exitOK, ""},
		{[]string{"-f", "-I"}, exitFailure, wantErr},
		{[]string{"-I", "-f"}, exitOK, ""},
		{[]string{"--interactive=once", "-f", "-I"}, exitFailure, wantErr},
		// The control: -f alone is the FR-8 behaviour this rule must not change.
		{[]string{"-f"}, exitOK, ""},
	} {
		t.Run(strings.Join(tc.argv, " "), func(t *testing.T) {
			dir := t.TempDir()
			basketForRun(t, dir)
			t.Chdir(dir)

			var out, errOut bytes.Buffer
			code := run(append(append([]string{}, tc.argv...), missing), strings.NewReader(""), &out, &errOut)
			if code != tc.wantCode {
				t.Errorf("exit = %d, want %d; stderr=%q", code, tc.wantCode, errOut.String())
			}
			if errOut.String() != tc.wantErr {
				t.Errorf("stderr = %q, want %q", errOut.String(), tc.wantErr)
			}
			if questionsIn(errOut.String()) != 0 {
				t.Errorf("stderr = %q, want no question about a missing operand", errOut.String())
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want empty", out.String())
			}
		})
	}
}
