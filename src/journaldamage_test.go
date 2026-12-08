package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Damage in a name, where the journal is read (FR-44, FR-56). encoding/json replaces
// every byte it cannot decode with U+FFFD, so before this rule a raw 0xE9 in an id read
// back as a name nobody wrote: --list reported an object that does not exist as missing,
// and --fsck called the file clean. The writer escapes everything above ASCII, so such a
// byte is damage, and a reader has to say so.

func TestIndexReadersDiagnoseANameThatIsNotUTF8(t *testing.T) {
	latin1 := string([]byte{0xe9})
	for _, tc := range []struct {
		name string
		// The source sits inside the working directory, because that is the scope of
		// --list: a record outside it would be filtered whether or not it parsed, and
		// the assertion below would then hold for the wrong reason.
		line func(dir string) string
	}{
		{
			name: "an id byte",
			line: func(dir string) string {
				return `{"v":1,"id":"caf` + latin1 + `.txt","src":"` + dir + `/cafe.txt","state":"trashed"}`
			},
		},
		{
			name: "a source byte",
			line: func(dir string) string {
				return `{"v":1,"id":"cafe.txt","src":"` + dir + `/caf` + latin1 + `.txt","state":"trashed"}`
			},
		},
		{
			// A lone surrogate escape is valid UTF-8 on the line and decodes to U+FFFD;
			// no writer here produces it, so it names nothing either.
			name: "a lone surrogate",
			line: func(dir string) string {
				return `{"v":1,"id":"caf\uDC80.txt","src":"` + dir + `/cafe.txt","state":"trashed"}`
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newListScratch(t)
			if err := os.MkdirAll(s.uidDir, 0o700); err != nil {
				t.Fatal(err)
			}
			line := tc.line(s.x) + "\n"
			if err := os.WriteFile(journalPath(s), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}

			code, out, errOut := runFrom(t, s.x, "--list")
			if code != exitOK {
				t.Errorf("--list exit = %d, want %d (stdout %q, stderr %q)", code, exitOK, out, errOut)
			}
			if want := "index: skipping malformed line 1"; !strings.Contains(errOut, want) {
				t.Errorf("stderr = %q, want %q", errOut, want)
			}
			if !strings.Contains(out, "0 entries") {
				t.Errorf("stdout = %q, want the damaged line to name nothing", out)
			}

			// --fsck counts the same line, which is what makes the damage an exit status
			// rather than a warning nobody reads (FR-56). What it must not do is report
			// the record as a finding: that would be the phantom object the check
			// exists to prevent.
			code, out, errOut = runFrom(t, s.x, "--fsck")
			if code != exitFailure {
				t.Errorf("--fsck exit = %d, want %d for a damaged journal", code, exitFailure)
			}
			if want := "index: skipping malformed line 1"; !strings.Contains(errOut, want) {
				t.Errorf("--fsck stderr = %q, want %q", errOut, want)
			}
			if out != "" {
				t.Errorf("--fsck stdout = %q, want no finding for a line that did not parse", out)
			}
		})
	}
}

// The other side of the same rule: a name that is not ASCII but is written by this
// program still reads back byte for byte, so the diagnosis cannot be "refuse anything
// that is not ASCII".
func TestIndexReadsBackANameWithHighBytes(t *testing.T) {
	s := newListScratch(t)
	name := "caf" + string([]byte{0xe9}) + ".txt"
	writeFile(t, filepath.Join(s.x, name))
	moveTo(t, s.x, name)
	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitOK || strings.Contains(errOut, "malformed") {
		t.Fatalf("--list exit = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !strings.Contains(out, name) {
		t.Errorf("stdout = %q, want the latin-1 name back byte for byte", out)
	}
}
