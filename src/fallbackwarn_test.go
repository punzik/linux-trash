package main

// D4-4 (docs/stage4.md): an unusable mount table changes the chosen trash root to the
// one the device rule names, and since the decision of 2026-12-07 that fallback says so
// — once per invocation — because a silent fallback chooses someone else's basket
// without the user knowing. These tests pin the warning itself, its boundary (a table
// that was read but does not cover the path is not "unreadable"), and the end-to-end
// case the decision was taken with: TRASH_MOUNTINFO pointing at a broken file.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fallbackWarnLine is the D4-4 warning exactly as diagf prints it, prefix included:
// the assertions compare whole output, so a second warning or a reworded one fails.
const fallbackWarnLine = "trash: warning: mount table unreadable, falling back to device rules\n"

// writeMountInfoFile is a TRASH_MOUNTINFO fixture of one file's content.
func writeMountInfoFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestFallbackWarnsOncePerInvocation is the warning's own contract: a view whose table
// cannot be read warns on the fallback, once, however many operands the run resolves
// with it — and an empty table is unusable the same way a malformed one is.
func TestFallbackWarnsOncePerInvocation(t *testing.T) {
	dir := canonicalPath(t, t.TempDir())

	t.Setenv("TRASH_MOUNTINFO", writeMountInfoFile(t, "garbage line\n"))
	var buf bytes.Buffer
	view := newFSView(&buf)
	for i := 0; i < 2; i++ {
		if _, err := view.rootOf(dir); err != nil {
			t.Fatalf("rootOf with the device-rule fallback: %v", err)
		}
	}
	if buf.String() != fallbackWarnLine {
		t.Errorf("stderr = %q, want exactly %q", buf.String(), fallbackWarnLine)
	}

	// An empty table reads without an error and still names nothing: the run falls
	// back the same way and says so the same way.
	t.Setenv("TRASH_MOUNTINFO", writeMountInfoFile(t, ""))
	buf.Reset()
	if _, err := newFSView(&buf).rootOf(dir); err != nil {
		t.Fatalf("rootOf with an empty table: %v", err)
	}
	if buf.String() != fallbackWarnLine {
		t.Errorf("empty table: stderr = %q, want exactly %q", buf.String(), fallbackWarnLine)
	}
}

// TestFallbackStaysSilentWithAUsableTable is the boundary D4-4 records: a table that
// was read but does not cover the path falls back without a warning — the table
// answered, the answer simply did not name a mount point, and the device rule is the
// next witness rather than a substitute for a broken one — and a covering table does
// not fall back at all.
func TestFallbackStaysSilentWithAUsableTable(t *testing.T) {
	dir := canonicalPath(t, t.TempDir())

	// 1. A valid table that does not cover the scratch: fallback, silence.
	t.Setenv("TRASH_MOUNTINFO", writeMountInfoFile(t,
		"1 0 8:1 / /somewhere rw - ext4 /dev/sda1 rw\n"))
	var buf bytes.Buffer
	sel, err := newFSView(&buf).rootOf(dir)
	if err != nil {
		t.Fatalf("rootOf with the device-rule fallback: %v", err)
	}
	if sel.source != rootFromDevice {
		t.Errorf("root source = %q, want device rule: without the fallback this part proves nothing", sel.source)
	}
	if buf.String() != "" {
		t.Errorf("a readable table that does not cover the path warned: %q", buf.String())
	}

	// 2. A valid table declaring the scratch a filesystem of its own: no fallback,
	// no warning, and the root comes from the table.
	t.Setenv("TRASH_MOUNTINFO", writeMountInfoFile(t,
		fmt.Sprintf("1 0 0:44 / %s rw - ext4 /dev/sda1 rw\n", dir)))
	buf.Reset()
	sel, err = newFSView(&buf).rootOf(dir)
	if err != nil {
		t.Fatalf("rootOf with a covering table: %v", err)
	}
	if sel.source != rootFromMountinfo {
		t.Errorf("root source = %q, want mountinfo", sel.source)
	}
	if buf.String() != "" {
		t.Errorf("a usable table warned: %q", buf.String())
	}
}

// TestFsRootOfWarnsOnUnusableTable is the one-shot path --init goes through: the same
// warning, and a call without a writer (the test fixtures, which build roots to compare
// against) stays silent — that is structural, there is no writer to capture.
func TestFsRootOfWarnsOnUnusableTable(t *testing.T) {
	dir := canonicalPath(t, t.TempDir())
	t.Setenv("TRASH_MOUNTINFO", writeMountInfoFile(t, "garbage line\n"))
	var buf bytes.Buffer
	if _, err := fsRootOf(dir, &buf); err != nil {
		t.Fatalf("fsRootOf with the device-rule fallback: %v", err)
	}
	if buf.String() != fallbackWarnLine {
		t.Errorf("stderr = %q, want exactly %q", buf.String(), fallbackWarnLine)
	}
	if _, err := fsRootOf(dir); err != nil {
		t.Fatalf("fsRootOf without a writer: %v", err)
	}
}

// TestFallbackWarnsInEveryMode pins the wiring D4-4 spread over the mode constructors:
// every mode resolves its root through a view, and a mode that forgets to pass its
// stderr would keep this test red. The move case above is the full end to end; these
// are the wiring half. The basket name cannot exist, so each mode lands on its
// "nothing here" line and the only warning-bearing stderr is the D4-4 one; the mode's
// own exit code is not part of this contract and is not asserted.
func TestFallbackWarnsInEveryMode(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TRASH_MOUNTINFO", writeMountInfoFile(t, "garbage line\n"))
	t.Setenv(trashDirNameVar, "trash-4cwarn-absent")

	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"list", []string{"--list"}},
		{"fsck", []string{"--fsck"}},
		{"restore", []string{"--restore", "260101000000-absent"}},
		{"purge", []string{"--purge", "-f", "260101000000-absent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, errOut := runFrom(t, scratch, tc.argv...)
			if n := strings.Count(errOut, "warning: mount table unreadable"); n != 1 {
				t.Errorf("--%s with an unusable table: warning count = %d, want exactly 1; stderr = %q",
					tc.name, n, errOut)
			}
		})
	}
}

// TestMoveWarnsOnUnusableMountTable is D4-4's case end to end: TRASH_MOUNTINFO points at
// a broken file, the run says so once, and the object still goes somewhere accounted —
// the basket the device rule names — rather than into a root nobody declared. The corpus
// runs with a valid synthetic table, so the warning cannot reach it; that the corpus
// stays green is the suite's own proof.
func TestMoveWarnsOnUnusableMountTable(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TRASH_MOUNTINFO", writeMountInfoFile(t, "garbage line\n"))
	// The basket override resolves its root with the same broken table in play, so the
	// fixture and the run agree on the root the device rule names; cleanup is the
	// helper's.
	basket := testBasketOverride(t, scratch, "trash-4cwarn")

	// The case needs a basket where the device rule put it: a root the user cannot
	// write is a machine the case cannot run on, and that is a skip, not a failure.
	root := filepath.Dir(basket)
	probe, err := os.MkdirTemp(root, "4cwarn-probe")
	if err != nil {
		t.Skipf("the device-rule root %s is not writable by this user (%v): the case needs a basket there", root, err)
	}
	os.Remove(probe)

	operand := filepath.Join(scratch, "obj.txt")
	writeFile(t, operand)
	cp := canonicalPath(t, operand)

	code, out, errOut := runFrom(t, scratch, cp)
	if code != exitOK {
		t.Fatalf("move with an unusable mount table exit = %d: %s%s", code, out, errOut)
	}
	if errOut != fallbackWarnLine {
		t.Errorf("stderr = %q, want exactly %q", errOut, fallbackWarnLine)
	}
	if _, err := lstatPath(cp); !os.IsNotExist(err) {
		t.Errorf("the operand is still at %s (lstat: %v); the move did not take it", cp, err)
	}
	uidDir := filepath.Join(basket, strconv.Itoa(os.Getuid()))
	records, err := readCrashJournal(t, uidDir)
	if err != nil {
		t.Fatalf("read the journal of the fallback basket: %v", err)
	}
	rec, ok := recordForSrc(records, cp)
	if !ok || rec.State != stateTrashed {
		t.Fatalf("the journal holds no trashed record for %s: %+v", cp, records)
	}
	if _, err := lstatPath(filepath.Join(uidDir, string(rec.ID))); err != nil {
		t.Errorf("the object is not in the basket as %q: %v", rec.ID, err)
	}
}
