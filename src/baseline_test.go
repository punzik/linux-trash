package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The corpus in testdata/rm-baseline records what GNU rm does. It is generated
// by scripts/baseline.sh and is the ground truth for the parity tests (AC-3)
// and for the quoting rules (FR-10). These tests check the corpus itself:
// structure, coverage, portability and reproducibility. Comparing trash against
// it happens in the stage that implements the behaviour.

const baselineDir = "../testdata/rm-baseline"

// baselineCase is one recorded invocation of rm.
type baselineCase struct {
	Case           string `json:"case"`
	Program        string `json:"program"`
	ProgramVersion string `json:"program_version"`
	Env            string `json:"env"`
	ArgsB64        string `json:"args_b64"`
	OperandB64     string `json:"operand_b64"`
	SetupB64       string `json:"setup_b64"`
	Exit           int    `json:"exit"`
	StdoutB64      string `json:"stdout_b64"`
	StderrB64      string `json:"stderr_b64"`

	path    string   // file the case was read from
	args    []string // decoded argv passed to rm (without the program itself)
	operand string   // single file operand of quoting cases, "" if not one
	stdout  []byte
	stderr  []byte
}

func loadBaselineAll(t *testing.T) []*baselineCase {
	t.Helper()
	entries, err := os.ReadDir(baselineDir)
	if err != nil {
		t.Fatalf("read corpus dir: %v", err)
	}
	var out []*baselineCase
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		out = append(out, loadBaselineCase(t, filepath.Join(baselineDir, e.Name())))
	}
	if len(out) == 0 {
		t.Fatalf("corpus %s is empty; run scripts/baseline.sh", baselineDir)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Case < out[j].Case })
	return out
}

func loadBaselineCase(t *testing.T, path string) *baselineCase {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var c baselineCase
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	c.path = path
	c.args = decodeNULList(t, c.ArgsB64, path)
	c.operand = string(decodeB64(t, c.OperandB64, path))
	c.stdout = decodeB64(t, c.StdoutB64, path)
	c.stderr = decodeB64(t, c.StderrB64, path)
	return &c
}

func decodeB64(t *testing.T, s, path string) []byte {
	t.Helper()
	if s == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("%s: base64: %v", path, err)
	}
	return b
}

// decodeNULList decodes an argument vector: NUL separated with one trailing
// NUL, so the final empty field is dropped. An empty input means no operands.
func decodeNULList(t *testing.T, s, path string) []string {
	t.Helper()
	raw := decodeB64(t, s, path)
	if len(raw) == 0 {
		return nil
	}
	if raw[len(raw)-1] != 0 {
		t.Fatalf("%s: argument vector must end with a NUL", path)
	}
	fields := strings.Split(string(raw[:len(raw)-1]), "\x00")
	return fields
}

// TestBaselineStructure pins the corpus format.
func TestBaselineStructure(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range loadBaselineAll(t) {
		if want := c.Case + ".json"; filepath.Base(c.path) != want {
			t.Errorf("%s: file name must match the case field %q", c.path, want)
		}
		if seen[c.Case] {
			t.Errorf("duplicate case %q", c.Case)
		}
		seen[c.Case] = true
		if c.Program != "rm" {
			t.Errorf("%s: program = %q, want rm", c.Case, c.Program)
		}
		if c.ProgramVersion == "" {
			t.Errorf("%s: program_version must be recorded for traceability", c.Case)
		}
		if c.SetupB64 == "" {
			t.Errorf("%s: setup must be recorded even when it is a no-op", c.Case)
		}
		for _, a := range c.args {
			if strings.ContainsRune(a, '\x00') {
				t.Errorf("%s: argument %q contains NUL", c.Case, a)
			}
		}
	}
}

// stage0RequiredCases are the behaviours stage 0 records because stage 1 builds
// on them: argument handling, the POSIX '.'/'..' rule, the -d/-r split, and the
// quoting names.
var stage0RequiredCases = []string{
	"no-operand", "no-operand-f",
	"no-preserve-root-abbrev", "preserve-root-bad-arg", "interactive-bad-when",
	"unrecognized-option", "invalid-short-option",
	"leading-hyphen", "leading-hyphen-v",
	"missing", "missing-force", "dup-operand",
	"dot-plain", "dot-component", "dotdot-component",
	"dir-no-r", "dir-force-no-r", "dir-d-nonempty", "dir-d-empty-v", "dir-trailing-slash",
	"unreadable-dir",
	"q-space", "q-single", "q-double", "q-both", "q-newline", "q-tab", "q-cr",
	"q-ctrl-a", "q-del", "q-esc", "q-nonutf8", "q-utf8-accent", "q-backslash",
	"q-leading-newline", "q-only-newline", "q-trailing-newline",
	"q-two-escapes", "q-only-two-escapes", "q-esc-print-esc",
	"q-print-esc-print-esc-print", "q-bs-print", "q-bs-only", "q-bs-newline",
	// Names mixing a single quote with a non-printable byte or with a byte that
	// forbids the double-quoted form.
	"q-single-newline", "q-single-ctrl", "q-single-backslash",
	"q-backtick-newline", "q-dollar-newline", "q-bang-newline", "q-double-newline",
	"q-form-21", "q-form-22", "q-form-23", "q-form-24", "q-form-26", "q-form-28",
	"q-form-29", "q-form-2a", "q-form-3b", "q-form-3c", "q-form-3d", "q-form-3e",
	"q-form-3f", "q-form-5b", "q-form-5c", "q-form-5e", "q-form-60", "q-form-7b",
	"q-form-7c", "q-form-7e",
	"q-form-ok-20", "q-form-ok-25", "q-form-ok-2b", "q-form-ok-2c", "q-form-ok-2d",
	"q-form-ok-2e", "q-form-ok-3a", "q-form-ok-40", "q-form-ok-5d", "q-form-ok-5f",
	"q-form-23-first", "q-form-7e-first", "q-form-hash-tilde",
	"q-esc-aft-quote", "q-esc-bef-quote", "q-lead-quote-ctrl", "q-trail-quote-ctrl",
	"q-two-quotes-ctrl", "q-quote-bs-ctrl", "q-quote-dq-ctrl", "q-only-quote-ctrl",
	"q-long-255", "q-long-254", "q-dash-start",
	"symlink-dangling-v", "r-symlink-to-dir",
	"fifo-i", "empty-file-i", "regular-file-i", "socket-i", "dir-i-r",
	"once-four", "once-one", "once-recursive", "interactive-always-decline",
	"write-protected-tty", "write-protected-no-tty",
	// --help/--version take effect where they appear (getopt), which the stage 0
	// stub reproduces.
	"version-then-bogus", "bogus-then-version", "help-then-bogus", "bogus-then-help",
	"force-with-arg", "recursive-with-arg", "f-then-version", "operand-then-version",
	"version-then-dashdash", "dashdash-version",
}

func TestBaselineCoversRequiredCases(t *testing.T) {
	present := map[string]bool{}
	for _, c := range loadBaselineAll(t) {
		present[c.Case] = true
	}
	for _, name := range stage0RequiredCases {
		if !present[name] {
			t.Errorf("corpus is missing required case %q", name)
		}
	}
}

// TestBaselinePortable keeps the corpus usable on other machines: no recorded
// message may leak a scratch directory path.
func TestBaselinePortable(t *testing.T) {
	for _, c := range loadBaselineAll(t) {
		for _, out := range [][]byte{c.stdout, c.stderr} {
			for _, marker := range []string{"/tmp/", "scratch", os.TempDir()} {
				if marker != "" && bytes.Contains(out, []byte(marker)) {
					t.Errorf("%s: output contains machine-specific path %q: %q", c.Case, marker, out)
				}
			}
		}
	}
}

// TestBaselineExitCodeConsistency: a diagnostic that reports a failure must come
// with a failing exit status. Prompts ("rm: remove ...? ") are not failures: a
// declined or skipped operand keeps exit 0 (FR-13).
func TestBaselineExitCodeConsistency(t *testing.T) {
	failureMarkers := []string{"cannot remove", "refusing to remove", "it is dangerous", "invalid option", "unrecognized option", "missing operand", "doesn't allow"}
	for _, c := range loadBaselineAll(t) {
		for _, m := range failureMarkers {
			if bytes.Contains(c.stderr, []byte(m)) && c.Exit == exitOK {
				t.Errorf("%s: stderr reports %q but exit is 0: %q", c.Case, m, c.stderr)
			}
		}
	}
}

// TestBaselineReproducible re-executes rm for every case and compares the
// recorded bytes. Opt-in: it needs the same rm build and an unprivileged user.
// It exists so a reviewer can prove the corpus was generated, not hand edited.
//
//	TRASH_BASELINE_VERIFY=1 go test ./src/ -run BaselineReproducible
func TestBaselineReproducible(t *testing.T) {
	if os.Getenv("TRASH_BASELINE_VERIFY") == "" {
		t.Skip("set TRASH_BASELINE_VERIFY=1 to re-execute rm against the corpus")
	}
	if os.Geteuid() == 0 {
		t.Skip("cases are recorded for an unprivileged user")
	}
	for _, c := range loadBaselineAll(t) {
		t.Run(c.Case, func(t *testing.T) {
			dir := t.TempDir()
			// Registered after TempDir, so it runs before Go's cleanup (LIFO)
			// and undoes setups that chmod 000 a directory.
			t.Cleanup(func() {
				// Two passes: the first can only fix the mode-000 directory
				// itself, the second then repairs what is inside it.
				runInDir(dir, "chmod", "-R", "u+rwX", ".")
				runInDir(dir, "chmod", "-R", "u+rwX", ".")
			})
			setup := string(decodeB64(t, c.SetupB64, c.path))
			if out, err := runInDir(dir, "bash", "-c", setup); err != nil {
				t.Fatalf("setup: %v: %s", err, out)
			}
			argv := append([]string{"rm"}, c.args...)
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = dir
			cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH")}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run() // /dev/null stdin is Go's default for unset Stdin
			code := 0
			if err != nil {
				var ee *exec.ExitError
				if !errors.As(err, &ee) {
					t.Fatalf("run rm: %v", err)
				}
				code = ee.ExitCode()
			}
			if code != c.Exit {
				t.Errorf("exit = %d, recorded %d (stderr %q)", code, c.Exit, stderr.String())
			}
			if !bytes.Equal(stdout.Bytes(), c.stdout) {
				t.Errorf("stdout = %q, recorded %q", stdout.String(), c.stdout)
			}
			if !bytes.Equal(stderr.Bytes(), c.stderr) {
				t.Errorf("stderr = %q, recorded %q", stderr.String(), c.stderr)
			}
		})
	}
}

// runInDir runs a command inside dir and returns its combined output.
func runInDir(dir, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}
