package main

// The machine-readable half of `--list` (FR-50, D3-8), apart from the listing tests because
// the questions are different: the table is read by a person who can see that a column is
// missing, this output is read by a program that cannot. So the tests here are about the
// field set and the exact bytes in it — a name that a decoder turns into something else is a
// broken listing even when the line parses, and the `id` of this output is the argument the
// next command takes.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestAC19JsonCarriesNoHumanText is the third sentence of AC-19. The check is that every
// line parses, because "valid JSONL" is a promise to a script: a header or a summary line
// in the middle of the stream is exactly what breaks `--list --json | jq`.
func TestAC19JsonCarriesNoHumanText(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	code, out, errOut := runFrom(t, s.x, "--list", "--json")
	if code != exitOK {
		t.Fatalf("--list --json exit = %d, stderr %q", code, errOut)
	}
	if strings.Contains(out, "entries") || strings.Contains(out, "ID  DATE") {
		t.Errorf("--list --json printed human text on stdout:\n%s", out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("--list --json printed %d lines for one object:\n%s", len(lines), out)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("the first line is not JSON (%v):\n%s", err, lines[0])
	}
	// The field set of D3-8: `--json` prints the record as it is, not a shorter set of it.
	// The list is spelled out rather than derived from the output, so that dropping a
	// field is a failing test and not a passing one that reads fewer names.
	for _, field := range []string{"v", "id", "src", "state", "utc", "uid", "gid", "mode",
		"type", "size", "dev", "ino", "nlink", "trash"} {
		if _, ok := rec[field]; !ok {
			t.Errorf("--json record has no %q field: %v", field, rec)
		}
	}
	if rec["state"] != stateTrashed {
		t.Errorf("state = %v, want %q", rec["state"], stateTrashed)
	}
	if errOut != "" {
		t.Errorf("--list --json wrote to stderr: %q", errOut)
	}
}

// TestAC19JsonCarriesTheRecordValues is the half the presence check could not reach: that
// the values in `--json` are the ones the journal holds, and for an orphan the ones the
// object holds. A listing that printed the right field names over invented numbers would
// pass a presence test, and the numbers are the reason a script reads this output at all —
// `mode` and `mtime` are what `--restore` promises to put back (D3-2), so whoever compares
// a basket against a plan compares these values.
func TestAC19JsonCarriesTheRecordValues(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	id := listIDFor(t, s.x, "one.txt")
	// An object the journal never heard of, so the same field names are checked against a
	// second source: for an orphan there is no record, and the only place these values
	// come from is the object itself.
	writeFile(t, filepath.Join(s.uidDir, "handmade.bin"))

	code, out, errOut := runFrom(t, s.x, "--list", "--all", "--json")
	if code != exitOK {
		t.Fatalf("--list --all --json exit = %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected two JSON lines, got %d:\n%s", len(lines), out)
	}

	fd := openPathForIndex(t, s.uidDir)
	recs, err := readIndex(fd, io.Discard)
	if err != nil {
		t.Fatalf("read the journal of %s: %v", s.uidDir, err)
	}
	rec, ok := recs[id]
	if !ok {
		t.Fatalf("the journal has no record for %q", id)
	}

	var listed map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &listed); err != nil {
		t.Fatalf("the first line is not JSON (%v):\n%s", err, lines[0])
	}
	for field, want := range map[string]any{
		"v": float64(rec.V), "state": rec.State, "utc": rec.UTC, "type": rec.Type,
		"size": float64(rec.Size), "mode": rec.Mode,
		"uid": float64(rec.UID), "gid": float64(rec.GID),
		"dev": float64(rec.Dev), "ino": float64(rec.Ino), "nlink": float64(rec.Nlink),
	} {
		if got := listed[field]; got != want {
			t.Errorf("--json %s = %#v, the journal says %#v", field, got, want)
		}
	}
	if got := string(jsonFieldBytes(t, lines[0], "src")); got != string(rec.Src) {
		t.Errorf("--json src = %q, the journal says %q", got, rec.Src)
	}

	// The orphan's line: same names, values from the object.
	var orphanLine string
	for _, l := range lines {
		if strings.Contains(l, `"handmade.bin"`) {
			orphanLine = l
		}
	}
	if orphanLine == "" {
		t.Fatalf("no JSON line for the unaccounted object:\n%s", out)
	}
	var shown map[string]any
	if err := json.Unmarshal([]byte(orphanLine), &shown); err != nil {
		t.Fatalf("the orphan line is not JSON (%v):\n%s", err, orphanLine)
	}
	st, err := lstatPath(filepath.Join(s.uidDir, "handmade.bin"))
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]any{
		"ino": float64(st.Ino), "nlink": float64(st.Nlink), "dev": float64(st.Dev),
		"uid": float64(os.Getuid()), "gid": float64(os.Getgid()),
		"mode": formatMode(uint32(st.Mode)),
	} {
		if got := shown[field]; got != want {
			t.Errorf("--json %s for an orphan = %#v, the object says %#v", field, got, want)
		}
	}
	if shown["orphan"] != true {
		t.Errorf("the orphan line does not say so: %s", orphanLine)
	}
	if shown["src"] != "" {
		t.Errorf("an orphan was given a source path it does not have: %v", shown["src"])
	}
	if got := string(jsonFieldBytes(t, orphanLine, "src")); got != "" {
		t.Errorf("the orphan's source path decoded to %q, want empty", got)
	}
}

// jsonFieldBytes takes one string field out of a JSON object and decodes it the way the
// journal's own type does, so a comparison here is a comparison of bytes. Reading the field
// into a Go string through a plain map loses that: the escapes in U+0080..U+00FF mean one
// byte each in this format (README says so for `--json`), and a decoder that turns them into
// code points returns a different string from the one on disk.
func jsonFieldBytes(t *testing.T, line, field string) byteString {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatalf("not a JSON object (%v):\n%s", err, line)
	}
	value, ok := raw[field]
	if !ok {
		t.Fatalf("the JSON line has no %q field:\n%s", field, line)
	}
	var out byteString
	if err := json.Unmarshal(value, &out); err != nil {
		t.Fatalf("cannot decode %q (%v):\n%s", field, err, value)
	}
	return out
}

// TestAC19JsonIdSurvivesTheDocumentedDecoding tests the promise README makes to a reader
// who is not this program: in an escaped name, each escape in U+0080..U+00FF stands for one
// byte. The decoding below is a fresh implementation of that sentence over the standard JSON
// decoder, with no help from `byteString` — which is the point. The other byte test in this
// file encodes and decodes with the program's own type, so it would stay green if the
// escaping changed but the type changed with it, while README went on describing the old
// rule. Here the two are compared through a rule written out separately, and the decoded
// bytes are then handed back to --list as an operand, because an `id` that no consumer can
// reproduce is not an identifier.
func TestAC19JsonIdSurvivesTheDocumentedDecoding(t *testing.T) {
	s := newListScratch(t)
	name := "caf\xe9.bin"
	writeFile(t, filepath.Join(s.x, name))
	moveTo(t, s.x, name)

	code, out, errOut := runFrom(t, s.x, "--list", "--all", "--json")
	if code != exitOK {
		t.Fatalf("--list --all --json exit = %d, stderr %q", code, errOut)
	}
	line := strings.TrimSuffix(out, "\n")
	if strings.Contains(line, "\n") {
		t.Fatalf("expected one JSON line, got:\n%s", out)
	}
	var shown struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(line), &shown); err != nil {
		t.Fatalf("the line is not JSON (%v):\n%s", err, line)
	}

	decoded, err := decodeDocumentedName(shown.ID)
	if err != nil {
		t.Fatalf("the rule README states does not apply to the id it printed (%q): %v", shown.ID, err)
	}

	// The name the object actually has in the basket, taken from the directory rather than
	// from any code that reads the journal.
	names, err := os.ReadDir(s.uidDir)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk string
	for _, e := range names {
		if e.Name() != indexName {
			onDisk = e.Name()
		}
	}
	if onDisk == "" {
		t.Fatalf("the basket holds nothing to name")
	}
	if decoded != onDisk {
		t.Fatalf("the documented decoding of %q is %q, the object in the basket is named %q",
			shown.ID, decoded, onDisk)
	}

	// And the id is usable: given back as an operand it selects exactly that object.
	code, listed, errOut := runFrom(t, s.x, "--list", decoded)
	if code != exitOK {
		t.Fatalf("--list <id> exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(listed, decoded) || !strings.Contains(listed, "1 entries") {
		t.Errorf("the id read from --json and decoded as README says does not select the object:\n%s", listed)
	}
}

// decodeDocumentedName is README's sentence in Go: parse JSON the usual way, then turn each
// code point of the name back into the one byte it stands for. Anything above U+00FF is a
// contradiction — the output promises one byte per escape, so a wider code point means the
// two have stopped agreeing, and saying so beats quietly replacing the name with something
// else.
func decodeDocumentedName(name string) (string, error) {
	out := make([]byte, 0, len(name))
	for _, r := range name {
		if r > 0xFF {
			return "", fmt.Errorf("U+%04X is above the one-byte range the output promises", r)
		}
		out = append(out, byte(r))
	}
	return string(out), nil
}

// TestAC19JsonCarriesTheBasketPathBytes is about the third path of the JSON line, and it
// exists because the first two were fixed and this one was not. The reason is instructive:
// every fixture in this package puts its scratch under t.TempDir(), whose name is ASCII, so
// no existing test could reach any path field with a byte that encoding/json cannot decode.
// The basket path is not an argument the user types, which is presumably why it was left
// plain — but it is printed in the same line as a `src` that is, and a script that decoded
// the line and found the basket it names does not exist has no way to know which field lied.
// The raw byte goes into the filesystem root here, which is where a user with a name like
// `café` on a stick has it.
func TestAC19JsonCarriesTheBasketPathBytes(t *testing.T) {
	outer := t.TempDir()
	root := filepath.Join(outer, "caf\xe9-root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := lstatPath(root)
	if err != nil {
		t.Fatal(err)
	}
	writeMountTable(t, fmt.Sprintf("1 0 %s / %s rw,relatime - ext4 /dev/sdaA rw\n",
		devString(st.Dev), escapeMountPath(root)))

	x := filepath.Join(root, "x")
	if err := os.Mkdir(x, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(x, "one.txt"))
	moveTo(t, x, "one.txt")

	code, out, errOut := runFrom(t, x, "--list", "--all", "--json")
	if code != exitOK {
		t.Fatalf("--list --all --json exit = %d, stderr %q", code, errOut)
	}
	if strings.Contains(out, "\ufffd") || strings.Contains(out, `\ufffd`) {
		t.Errorf("--json substituted U+FFFD for a byte of the basket path (NFR-8): %q", out)
	}
	want := filepath.Join(root, trashDirName, strconv.Itoa(os.Getuid()))
	got := string(jsonFieldBytes(t, strings.TrimSuffix(out, "\n"), "trash"))
	if got != want {
		t.Errorf("the trash field decoded to %q, the basket is at %q", got, want)
	}
	// The only property a reader can check on its own: the path it decoded is a directory.
	if _, err := lstatPath(got); err != nil {
		t.Errorf("the decoded basket path is not a directory: %v", err)
	}
	// The human summary line prints the same bytes; two renderings of one run must not
	// disagree about where the basket is.
	code, human, errOut := runFrom(t, x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list --all exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(human, want) {
		t.Errorf("the summary line names a different basket than --json:\nwant %q in\n%s", want, human)
	}
}
