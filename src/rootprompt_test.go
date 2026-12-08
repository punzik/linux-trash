package main

// FR-13 and AC-6 as root (stage 5, dev/stage5.md 5b).
//
// The write-protected question is defined by `faccessat(AT_EACCESS, W_OK)` giving EACCES, and
// for root that call succeeds on any file: nothing is write-protected, so nothing is asked.
// The interactive modes are a different matter and keep their force — `-i` asks about every
// object, write-protected or not, which is what rm does as root too.
//
// This is the case stage 5 exists for. As uid 1000 it skips, and the gate's `root` step
// requires it to pass rather than skip: a run that skipped here would be a step that proved
// nothing while reporting green.

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestRootIsNeverAskedAboutWriteProtection(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("this is the root branch of FR-13: as uid 1000 the write-protected question is real")
	}
	for _, tc := range []struct {
		name    string
		argv    []string
		answer  string
		wantAsk bool
		// wantQuestion is the whole prompt, and it is the place the root branch is visible:
		// the object is mode 444 and the question still says "regular file", not
		// "write-protected regular file".
		wantQuestion string
		wantMoved    bool
	}{
		{
			name: "a presumed terminal asks nothing about a write-protected file",
			argv: []string{"---presume-input-tty"}, answer: "y\n",
			wantAsk: false, wantMoved: true,
		},
		{
			// The alias AC-6 puts next to `-i`: the same question, and the same absence of the
			// write-protected wording.
			name: "--interactive=always asks the same question",
			argv: []string{"--interactive=always"}, answer: "y\n",
			wantAsk: true, wantQuestion: "trash: remove regular file %s? ", wantMoved: true,
		},
		{
			name: "-i asks anyway, without the write-protected wording",
			argv: []string{"-i"}, answer: "y\n",
			wantAsk: true, wantQuestion: "trash: remove regular file %s? ", wantMoved: true,
		},
		{
			name: "-i and a refusal leaves the object alone",
			argv: []string{"-i"}, answer: "n\n",
			wantAsk: true, wantQuestion: "trash: remove regular file %s? ", wantMoved: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixedMoveClock(t)
			dir := t.TempDir()
			basketForRun(t, dir)
			victim := readOnlyFile(t, dir, "x", "x")

			var out, errOut bytes.Buffer
			code := run(append(append([]string{}, tc.argv...), victim), strings.NewReader(tc.answer), &out, &errOut)

			if code != exitOK {
				t.Errorf("exit = %d, want %d (stderr %q)", code, exitOK, errOut.String())
			}
			_, err := lstatPath(victim)
			if moved := os.IsNotExist(err); moved != tc.wantMoved {
				t.Errorf("moved = %v, want %v (stderr %q)", moved, tc.wantMoved, errOut.String())
			}
			asked := strings.Contains(errOut.String(), "? ")
			if asked != tc.wantAsk {
				t.Errorf("asked = %v, want %v (stderr %q)", asked, tc.wantAsk, errOut.String())
			}
			if !tc.wantAsk {
				// The silent path is half the rule: anything at all here means the engine
				// started explaining a question it had decided not to ask.
				if errOut.Len() != 0 {
					t.Errorf("stderr = %q, want nothing asked", errOut.String())
				}
				return
			}
			want := fmt.Sprintf(tc.wantQuestion, quoteName(victim))
			if errOut.String() != want {
				t.Errorf("stderr = %q, want %q", errOut.String(), want)
			}
		})
	}
}
