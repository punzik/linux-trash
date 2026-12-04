package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The damaged basket (FR-51), seen through `--list`. These cases share a shape: the
// journal and the directory disagree, and the listing has to say so instead of picking a
// side. They are apart from list_test.go because the fixture there is built by moving
// things and every assertion there is about the *scope* of a listing, while every
// assertion here is about a basket the program did not leave in this state — which is the
// one kind of state a test has to create by hand, and the reason it is fenced off in its
// own file rather than mixed in with the ordinary cases.
//
// The rule all of them test against is the one list.go states: a record accounts for an
// object while its state is `staged` or `trashed`; anything else leaves the object, if it
// is still there, unaccounted for — an orphan.

// TestListMarksMissingAndOrphan is FR-51, both marks, in the two ways the specification
// says they arise: a record whose object is gone, and an object no record accounts for.
func TestListMarksMissingAndOrphan(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "gone.txt"))
	writeFile(t, filepath.Join(s.x, "kept.txt"))
	moveTo(t, s.x, "gone.txt", "kept.txt")

	// The object the user deleted from the basket by hand. This is the one place a test
	// touches the basket directly, and it is allowed to: the basket is a directory, and a
	// user with a shell can empty part of it. --list has to survive that.
	victim := filepath.Join(s.uidDir, listIDFor(t, s.x, "gone.txt"))
	if err := os.Remove(victim); err != nil {
		t.Fatalf("remove the basket object %s: %v", victim, err)
	}
	// The object the journal never heard of.
	writeFile(t, filepath.Join(s.uidDir, "handmade.bin"))

	// --all, not the default scope: an orphan has no source directory, so the "what did
	// I remove from here" scope cannot contain it (see selectListItems).
	code, out, errOut := runFrom(t, s.x, "--list", "--all")
	if code != exitOK {
		t.Fatalf("--list exit = %d, stderr %q", code, errOut)
	}
	missingLine := lineWith(out, "gone.txt")
	if !strings.Contains(missingLine, "  ["+stateMissing+"]") {
		t.Errorf("the object removed by hand is not marked [%s]: %q", stateMissing, missingLine)
	}
	orphanLine := lineWith(out, "handmade.bin")
	if !strings.Contains(orphanLine, "  ["+markOrphan+"]") {
		t.Errorf("the object without a record is not marked [%s]: %q", markOrphan, orphanLine)
	}
	// L-1: the date of an orphan is the object's own mtime, because there is no recorded
	// stamp to print and a column of `-` cannot be read by eye or sorted. The comparison is
	// with the filesystem, not with the listing.
	st, err := lstatPath(filepath.Join(s.uidDir, "handmade.bin"))
	if err != nil {
		t.Fatal(err)
	}
	wantDate := time.Unix(st.Mtim.Sec, st.Mtim.Nsec).UTC().Format(time.RFC3339)
	if got := strings.Split(orphanLine, "  ")[1]; got != wantDate {
		t.Errorf("the orphan's DATE(UTC) column is %q, the object's mtime is %q", got, wantDate)
	}
	// The object nothing did carries no mark: a tag on every line would say nothing.
	if marked := lineWith(out, "kept.txt"); strings.Contains(marked, "[") {
		t.Errorf("an ordinary object carries a mark: %q", marked)
	}
	// An orphan has no source path to name; the ID column is the only name it has.
	if !strings.Contains(orphanLine, "  -  [") {
		t.Errorf("the orphan line names a source it cannot have: %q", orphanLine)
	}
}

// TestListDoesNotListTheJournal: index.jsonl sits in the basket next to the objects and is
// not one of them. Reporting it would put a false `orphan` in every listing of every
// basket, forever.
func TestListDoesNotListTheJournal(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	_, out, _ := runFrom(t, s.x, "--list", "--all")
	if strings.Contains(out, indexName) {
		t.Errorf("--list shows the journal as an object:\n%s", out)
	}
}

// TestListOnAbsentBasketIsNotAnError: a filesystem whose basket was never created has
// nothing to list, and "nothing" is an answer, not a failure. It also pins the promise that
// --list does not create the basket on the way to saying so.
func TestListOnAbsentBasketIsNotAnError(t *testing.T) {
	s := newListScratch(t)

	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitOK {
		t.Fatalf("--list on an absent basket exit = %d, stderr %q", code, errOut)
	}
	if !strings.HasPrefix(lastLine(out), "0 entries") {
		t.Errorf("--list on an absent basket did not report zero objects:\n%s", out)
	}
	if _, err := lstatPath(filepath.Join(s.root, trashDirName)); !os.IsNotExist(err) {
		t.Errorf("--list created %s: %v", filepath.Join(s.root, trashDirName), err)
	}
}

// TestListIsReadOnly is the read-only half of FR-50, checked the way AC-25 checks dry-run:
// not by reading the code for a missing write, but by comparing what is on disk before and
// after. An extra object, a rewritten journal or a new directory all fail it.
func TestListIsReadOnly(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	writeFile(t, filepath.Join(s.y, "two.txt"))
	moveTo(t, s.x, "one.txt")
	moveTo(t, s.y, "two.txt")

	before := listBasketState(t, s.uidDir)
	if _, out, errOut := runFrom(t, s.x, "--list", "--all", "--json"); out == "" {
		t.Fatalf("--list --json printed nothing, stderr %q", errOut)
	}
	after := listBasketState(t, s.uidDir)

	if before != after {
		t.Errorf("the basket changed shape across a --list:\nbefore %s\nafter  %s", before, after)
	}
}

// TestListRefusesUnsafeBasket is FR-26 reached through the new mode: the listing reads the
// same basket the move writes, so it has to refuse the same basket, or a read-only mode
// would become the way to reach an unsafe directory that every other mode refuses.
func TestListRefusesUnsafeBasket(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")

	uidPath := filepath.Join(s.root, trashDirName, strconv.Itoa(os.Getuid()))
	if err := os.Chmod(uidPath, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(uidPath, perUserMode) })

	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitFailure {
		t.Fatalf("--list on a basket with the wrong mode exit = %d, want %d (stdout %q)", code, exitFailure, out)
	}
	if !strings.Contains(errOut, "unsafe trash directory") {
		t.Errorf("--list on an unsafe basket did not report FR-26: %q", errOut)
	}
}

// TestListNamesSurviveBytes is NFR-8 through the listing: a name that is not valid UTF-8
// is printed as the bytes it is, in the table and in the JSON, and the JSON form stays
// parseable. A listing that mangled such a name would hand the user an id that --restore
// cannot take back: the id in a listing is an argument, not a description.
//
// The byte has to be one no decoder can map. A lone 0xe9 is not valid UTF-8, and there is
// no substitution a conforming writer is allowed to make for it. The first draft of this
// test wrote `"caf\u00e9.txt"`, which in Go source is the *rune* U+00E9 encoded as two
// perfectly valid UTF-8 bytes: it proved nothing about this property and stayed green
// against a JSON writer that did substitute U+FFFD.
func TestListNamesSurviveBytes(t *testing.T) {
	s := newListScratch(t)
	name := "caf\xe9.txt" // a lone 0xe9: not valid UTF-8, and not mappable
	if err := os.WriteFile(filepath.Join(s.x, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	moveTo(t, s.x, name)
	// The name the basket actually holds, read from the directory: the id in the listing
	// has to be those bytes, not a rendering of them.
	entries, err := os.ReadDir(s.uidDir)
	if err != nil {
		t.Fatal(err)
	}
	var idOnDisk string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "-"+name) {
			idOnDisk = e.Name()
		}
	}
	if idOnDisk == "" {
		t.Fatalf("the basket does not hold the moved object: %v", entries)
	}

	code, out, errOut := runFrom(t, s.x, "--list")
	if code != exitOK {
		t.Fatalf("--list exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, name) {
		t.Errorf("the listing did not print the bytes of the name:\n%q", out)
	}

	jsonCode, jsonOut, errOut := runFrom(t, s.x, "--list", "--json")
	if jsonCode != exitOK {
		t.Fatalf("--list --json exit = %d, stderr %q", jsonCode, errOut)
	}
	raw := strings.TrimSuffix(jsonOut, "\n")
	if strings.Contains(raw, "\ufffd") || strings.Contains(raw, `\ufffd`) {
		t.Errorf("--list --json substituted U+FFFD for a byte it could not decode (NFR-8): %q", raw)
	}
	// The round trip a consumer does: the project's own decoder for a journal string.
	// A plain `string` field would be a lossy target here — encoding/json replaces
	// undecodable bytes with U+FFFD on the way in, exactly as it does on the way out —
	// so the check reads the field the way the journal reads it.
	var rec struct {
		ID  byteString `json:"id"`
		Src byteString `json:"src"`
	}
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		t.Fatalf("--list --json is not parseable with a byte name (%v):\n%s", err, raw)
	}
	if string(rec.ID) != idOnDisk {
		t.Errorf("the json id is not the bytes of the basket name:\n got %q\nwant %q", rec.ID, idOnDisk)
	}
	if !strings.Contains(string(rec.Src), name) {
		t.Errorf("the json src lost the bytes of the source path: %q", rec.Src)
	}
	// The id printed by the human listing is the same string a script got in JSON: two
	// names for one object would give the user an argument --restore cannot take.
	if !strings.Contains(out, idOnDisk) {
		t.Errorf("the human listing does not print the id the basket holds: %q", idOnDisk)
	}
}

// TestOrphanIsOutOfTheDefaultScope pins the rule selectListItems states: the scope of a
// listing without operands answers "what did I remove from here?", and an object with no
// record answers nothing about any directory. So the orphan is not in that scope, and it
// is not hidden either — `--all` shows it, and so does its id, which is how the user who
// was told about it by `--all` looks at it again.
func TestOrphanIsOutOfTheDefaultScope(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "one.txt"))
	moveTo(t, s.x, "one.txt")
	name := "handmade.bin"
	writeFile(t, filepath.Join(s.uidDir, name))

	_, scoped, _ := runFrom(t, s.x, "--list")
	if strings.Contains(scoped, name) {
		t.Errorf("the default scope of a listing contains an object with no source directory:\n%s", scoped)
	}
	if !strings.Contains(scoped, "one.txt") {
		t.Errorf("the default scope lost the record it should contain:\n%s", scoped)
	}

	_, wide, _ := runFrom(t, s.x, "--list", "--all")
	if !strings.Contains(wide, name) {
		t.Errorf("--all does not show the orphan it must have marked:\n%s", wide)
	}

	id := lineWith(wide, name)
	if id == "" {
		t.Fatal("no orphan line to take an id from")
	}
	id = strings.Fields(id)[0]
	_, byID, _ := runFrom(t, s.x, "--list", id)
	if !strings.Contains(byID, name) {
		t.Errorf("naming the orphan by its id does not find it:\n%s", byID)
	}
}

// TestJSONCarriesTheMarks is the machine half of FR-51 and of D3-1: `state` keeps the word
// the journal wrote, and the two marks are fields of their own. A reader that had to
// compare one string could not tell "the record says the object is here and the directory
// disagrees" from "the record itself says the object is not here", and for an interrupted
// operation those are two different problems — one is `--fsck`, the other is nothing.
func TestJSONCarriesTheMarks(t *testing.T) {
	s := newListScratch(t)
	writeFile(t, filepath.Join(s.x, "gone.txt"))
	writeFile(t, filepath.Join(s.x, "staged.txt"))
	moveTo(t, s.x, "gone.txt", "staged.txt")
	// The ids are read before the journal is edited: a later record changes the source
	// path the listing shows, and a lookup by name after that would be a lookup of the
	// record the test just wrote.
	goneID, stagedID := listIDFor(t, s.x, "gone.txt"), listIDFor(t, s.x, "staged.txt")
	if err := os.Remove(filepath.Join(s.uidDir, goneID)); err != nil {
		t.Fatalf("remove the basket object: %v", err)
	}
	// The record of an interrupted operation: the `staged` line becomes the last word
	// about an object that is not in the basket, which is what a kill between the two
	// phases of the move leaves behind.
	if err := os.Remove(filepath.Join(s.uidDir, stagedID)); err != nil {
		t.Fatalf("remove the staged object: %v", err)
	}
	appendJournalRecord(t, s.uidDir, stagedID, stateStaged, filepath.Join(s.x, "staged.txt"))
	writeFile(t, filepath.Join(s.uidDir, "handmade.bin"))

	code, out, errOut := runFrom(t, s.x, "--list", "--all", "--json")
	if code != exitOK {
		t.Fatalf("--list --json exit = %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected three JSON lines, got %d:\n%s", len(lines), out)
	}
	byID := map[string]map[string]any{}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line is not JSON (%v): %s", err, line)
		}
		var id string
		if err := json.Unmarshal([]byte(line), &struct {
			ID *string `json:"id"`
		}{&id}); err != nil {
			t.Fatal(err)
		}
		byID[id] = rec
	}

	// 1. A `trashed` record whose object the user removed from the basket by hand.
	gone := byID[goneID]
	if gone == nil || gone["state"] != stateTrashed || gone["missing"] != true {
		t.Errorf("the object removed from the basket is not state %q with missing:true: %v", stateTrashed, gone)
	}
	if _, ok := gone["orphan"]; ok {
		t.Errorf("a record that exists is reported as an orphan: %v", gone)
	}

	// 2. The same damage on a record of an interrupted operation: the journal still says
	// `staged`, and D3-1 is the reason that word survives the mark.
	staged := byID[stagedID]
	if staged == nil || staged["state"] != stateStaged || staged["missing"] != true {
		t.Errorf("the interrupted record lost its %q state: %v", stateStaged, staged)
	}

	// 3. An object no record accounts for.
	var orphanRec map[string]any
	for _, rec := range byID {
		if rec["state"] == markOrphan {
			orphanRec = rec
		}
	}
	if orphanRec == nil || orphanRec["orphan"] != true {
		t.Errorf("no line with state %q and orphan:true: %v", markOrphan, byID)
	}
	if _, ok := orphanRec["missing"]; ok {
		t.Errorf("an orphan carries the other mark: %v", orphanRec)
	}
}
