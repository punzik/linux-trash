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

// TestUnregisteredModesRefuse pins the half of the safety property that is left after
// the removal path landed: the mode this build implements is registered, and every mode
// that is not implemented yet is still reported as not implemented instead of doing
// something partial with the basket (FR-1, FR-30, NFR-4). Those modes arrive in stage 3.
func TestUnregisteredModesRefuse(t *testing.T) {
	if _, ok := modes[modeRemove]; !ok {
		t.Fatal("modeRemove is not registered; substage 1c2 owns it")
	}
	for _, argv := range [][]string{
		{"--list"},
		{"--restore", "id"},
		{"--purge"},
		{"--fsck"},
		{"--init", "/tmp"},
	} {
		code, out, errOut := runOnce(t, argv...)
		if code != exitFailure {
			t.Errorf("run(%v) exit = %d, want %d", argv, code, exitFailure)
		}
		if out != "" {
			t.Errorf("run(%v) stdout = %q, want empty: an unimplemented mode may report nothing as done", argv, out)
		}
		if !strings.Contains(errOut, "not implemented at this build stage") {
			t.Errorf("run(%v) stderr = %q, want the not-implemented notice", argv, errOut)
		}
	}
}

// TestNoOperandsCoversBothExitCodes is the FR-7/AC-5 pair: without -f the invocation is
// an error with the try-help line, with -f it succeeds in silence.
func TestNoOperandsCoversBothExitCodes(t *testing.T) {
	code, out, errOut := runOnce(t, "--")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if errOut != "trash: missing operand\n"+tryHelp+"\n" {
		t.Errorf("stderr = %q, want the missing-operand pair", errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	code, out, errOut = runOnce(t, "-f")
	if code != exitOK {
		t.Errorf("trash -f exit = %d, want %d", code, exitOK)
	}
	if out != "" || errOut != "" {
		t.Errorf("trash -f output = %q/%q, want none", out, errOut)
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
