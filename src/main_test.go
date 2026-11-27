package main

import (
	"bytes"
	"strings"
	"testing"
)

// runOnce drives the whole command line through run(), which is the body of
// main; nothing here needs a terminal or a filesystem.
func runOnce(t *testing.T, argv ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(argv, strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersionAndHelp(t *testing.T) {
	t.Run("version", func(t *testing.T) {
		code, out, errOut := runOnce(t, "--version")
		if code != exitOK {
			t.Errorf("exit = %d, want %d", code, exitOK)
		}
		if want := "trash (linux-trash) "; !strings.HasPrefix(out, want) {
			t.Errorf("stdout = %q, want it to start with %q", out, want)
		}
		if errOut != "" {
			t.Errorf("stderr = %q, want empty", errOut)
		}
	})
	t.Run("help", func(t *testing.T) {
		code, out, errOut := runOnce(t, "--help")
		if code != exitOK {
			t.Errorf("exit = %d, want %d", code, exitOK)
		}
		want := "Usage: trash [OPTION]... [FILE]...\n" +
			"Move the FILE(s) to .trash instead of unlinking them.\n"
		if out != want {
			t.Errorf("stdout = %q, want the usage block %q", out, want)
		}
		if errOut != "" {
			t.Errorf("stderr = %q, want empty", errOut)
		}
	})
}

// TestNothingCanBeMovedYet pins the safety property that holds until substage 1c:
// no operation
// mode is registered, so no operand can reach a half-implemented removal path
// (FR-30, NFR-4). Stage 1 removes the empty-map assertion as it registers
// modeRemove.
func TestStage0CannotMoveAnything(t *testing.T) {
	if len(modes) != 0 {
		t.Errorf("modes map must be empty until substage 1c, got %v", modes)
	}
	for _, argv := range [][]string{
		{"file"},
		{"-f"},
		{"-r", "dir"},
		{"--list"},
		{"--restore", "id"},
		{"--init", "/tmp"},
		{"--"},
	} {
		code, out, errOut := runOnce(t, argv...)
		if code != exitFailure {
			t.Errorf("run(%v) exit = %d, want %d", argv, code, exitFailure)
		}
		if out != "" {
			t.Errorf("run(%v) stdout = %q, want empty: nothing may be reported as done", argv, out)
		}
		if !strings.Contains(errOut, "not implemented at this build stage") {
			t.Errorf("run(%v) stderr = %q, want the not-implemented notice", argv, errOut)
		}
	}
}

func TestUsageErrorsPrintTryHelp(t *testing.T) {
	code, out, errOut := runOnce(t, "--bogus")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	for _, want := range []string{"trash: unrecognized option '--bogus'\n", tryHelp + "\n"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr = %q, want it to contain %q", errOut, want)
		}
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
}

// TestNotImplementedDoesNotPrintTryHelp: the not-implemented notice is not an argument
// error, so the try-help line would be misleading (FR-7).
func TestNotImplementedDoesNotPrintTryHelp(t *testing.T) {
	_, _, errOut := runOnce(t, "file")
	if strings.Contains(errOut, "Try 'trash --help'") {
		t.Errorf("stderr = %q, want no try-help line for a not-implemented notice", errOut)
	}
}

func TestMountinfoPathOverride(t *testing.T) {
	// §6: TRASH_MOUNTINFO redirects the table for tests, anything else is the
	// kernel table.
	t.Setenv("TRASH_MOUNTINFO", "")
	if got := mountinfoPath(); got != "/proc/self/mountinfo" {
		t.Errorf("mountinfoPath() with an empty override = %q", got)
	}
	t.Setenv("TRASH_MOUNTINFO", "/tmp/table")
	if got := mountinfoPath(); got != "/tmp/table" {
		t.Errorf("mountinfoPath() with an override = %q, want /tmp/table", got)
	}
}
