package main

// AC-14 (FR-42, NFR-1) from the side that matters: a real process, killed by a real
// SIGKILL while it sits between the two phases of the journal, must leave every object
// accounted for. The journal unit tests cannot show that: nothing there is ever
// half-finished. So this test spawns the program and kills it.
//
// The kill is external (D4-1): no seam in the product around the rename, and adding
// one for a test is what AC-24 forbids. The witness polls the journal like the
// collision test's witness and fires while the window is open â a `staged` record with
// no `trashed` pair and at least one completed move behind it (D4-12): the completed
// ones whose `--restore=<id>` returns the file, the interrupted one that `--fsck`
// classifies as `staged` while `--restore` refuses it (D3-1).
//
// The fixture stands on a disk-backed root (TRASH_TEST_DISK_ROOT when the caller names
// one, otherwise the first candidate whose journal flush is slow enough): the window is the journal's
// fsync â milliseconds on a disk, microseconds on a tmpfs â and a kill after the
// commit proves nothing; slowSyncDir says so and skips on a fast root, and a round
// whose window was never observed is not counted. Two crash shapes exist (review 4a):
// before the rename (object on its place) or in the renameâcommit gap (object already
// in the basket). One round in four aims at the second; that window is microseconds
// wide, so those rounds are best effort and the verdict names the shapes actually
// proven rather than claimed.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// crashRounds is the ceiling on attempts per run; crashOperands, the operand count of
// one attempt, keeps a completed record in the journal by the time the window opens.
const (
	crashRounds   = 15
	crashOperands = 6
)

// crashRoundTimeout bounds one attempt: only there to keep a wedged child from the suite.
const crashRoundTimeout = 30 * time.Second

// TestAC14CrashBetweenPhasesKeepsEveryObject is AC-14: SIGKILL between the phases of
// FR-42 leaves every object accounted for; `--fsck` classifies the interrupted record
// as `staged`; `--restore=<id>` returns the file of every completed move (D4-12).
func TestAC14CrashBetweenPhasesKeepsEveryObject(t *testing.T) {
	dir, wantWindow := slowSyncDir(t)
	t.Logf("the window the killer aims at is the journal's flush to disk; this root flushes in %s", wantWindow)

	bin := buildParityBinary(t)
	conclusive := 0
	placeRounds, basketRounds := 0, 0
	var lastOutput string
	for round := 0; round < crashRounds; round++ {
		f, hit := crashRound(t, bin, dir, round)
		if f.childOutput != "" {
			lastOutput = f.childOutput
		}
		if !hit {
			continue // the window was never observed; this round proved nothing
		}
		conclusive++
		if f.shape == "basket" {
			basketRounds++
		} else {
			placeRounds++
		}
		verifyCrashInvariants(t, f)
	}
	if conclusive == 0 {
		t.Fatalf("in %d rounds the SIGKILL never landed inside the crash window; last child output:\n%s", crashRounds, lastOutput)
	}
	if basketRounds == 0 {
		t.Logf("no round proved the renamed-but-uncommitted shape this run: the window is the " +
			"rename→commit gap, microseconds wide; boundary recorded in dev/stage4.md")
	}
	t.Logf("AC-14: %d of %d rounds were conclusive (%d place, %d basket), every object "+
		"accounted in every one", conclusive, crashRounds, placeRounds, basketRounds)
}

// crashFixture is one attempt: scratch, basket, operands with payloads, and the journal
// as the program's own reader saw it after the kill.
type crashFixture struct {
	dir         string
	basket      string
	uidDir      string
	operands    []string
	payloads    map[string]string // operand path -> the exact bytes it must hold
	records     map[string]indexRecord
	stagedIDs   []string
	trashedIDs  []string
	childOutput string
	shape       string // "place" or "basket": what the kill actually left (review 4a)
}

// crashRound runs one attempt: the child moves the operands, the witness kills it while
// the window is open. The second result says whether the round proved anything.
func crashRound(t *testing.T, bin, root string, round int) (crashFixture, bool) {
	t.Helper()
	f := crashFixture{payloads: map[string]string{}}

	// A distinct basket per round: the override name carries the pid.
	f.dir = filepath.Join(root, fmt.Sprintf("crash%d", round))
	if err := os.Mkdir(f.dir, 0o700); err != nil {
		t.Fatalf("round %d: mkdir %s: %v", round, f.dir, err)
	}
	t.Cleanup(func() { os.RemoveAll(f.dir) })
	f.basket = testBasketOverride(t, f.dir, fmt.Sprintf("trash-ac14crash%d", round))
	f.uidDir = filepath.Join(f.basket, strconv.Itoa(os.Getuid()))

	var args []string
	for i := 0; i < crashOperands; i++ {
		p := filepath.Join(f.dir, fmt.Sprintf("obj%d", i))
		payload := "payload " + strconv.Itoa(round) + "-" + strconv.Itoa(i)
		if err := os.WriteFile(p, []byte(payload), 0o600); err != nil {
			t.Fatalf("round %d: write %s: %v", round, p, err)
		}
		// The operand goes over canonically: the journal stores the source with its
		// directory resolved, so the payload is keyed by the canonical name too (review 4a).
		cp := canonicalPath(t, p)
		f.payloads[cp] = payload
		f.operands = append(f.operands, cp)
		args = append(args, cp)
	}

	cmd := exec.Command(bin, args...)
	cmd.Dir = f.dir
	// A minimal environment: an inherited TRASH_MOUNTINFO or TRASH_DIRNAME would move the basket.
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"),
		trashDirNameVar + "=" + filepath.Base(f.basket)}
	out := new(bytes.Buffer)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("round %d: start child: %v", round, err)
	}

	type childResult struct{ output string }
	results := make(chan childResult, 1)
	go func() {
		_ = cmd.Wait()
		results <- childResult{output: out.String()}
	}()

	// The witness loop: poll the journal until the window is open, then kill. No sleep â
	// the window is the child's own fsync, milliseconds wide, and a slept poll can miss
	// it on a loaded machine (review 4a). A child that finished on its own ends the round
	// unconditionally: nothing was interrupted, and the round proves nothing. One round in
	// four aims at the shape-B gap; the rest keep the place-shape sample.
	aimBasket := round%4 == 1
	deadline := time.Now().Add(crashRoundTimeout)
	for {
		select {
		case r := <-results:
			f.childOutput = r.output
			return f, false
		default:
		}
		if states, ok := readJournalStates(f.uidDir); ok && crashWindowOpen(states, f.uidDir, aimBasket) {
			if err := cmd.Process.Kill(); err != nil {
				// The child finished between the observation and the signal: not counted.
				r := <-results
				f.childOutput = r.output
				return f, false
			}
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			select {
			case r := <-results:
				t.Fatalf("round %d: the child did not move %d operands in %s; output:\n%s",
					round, crashOperands, crashRoundTimeout, r.output)
			case <-time.After(crashRoundTimeout):
				t.Fatalf("round %d: the child ignored the SIGKILL for %s (wedged before the window?)",
					round, crashRoundTimeout)
			}
		}
	}
	// Bounded: a child in uninterruptible I/O ignores SIGKILL; the failure names the round.
	select {
	case r := <-results:
		f.childOutput = r.output
	case <-time.After(crashRoundTimeout):
		_ = cmd.Process.Kill()
		t.Fatalf("round %d: the child did not exit within %s of the SIGKILL (uninterruptible I/O?)",
			round, crashRoundTimeout)
	}

	// The kill may have landed after the commit: read once more; an interrupted record must remain.
	records, err := readCrashJournal(t, f.uidDir)
	if err != nil {
		t.Fatalf("round %d: the journal of a crashed run must still read (FR-44): %v\n%s",
			round, err, f.childOutput)
	}
	f.records = records
	for id, rec := range records {
		switch rec.State {
		case stateStaged:
			f.stagedIDs = append(f.stagedIDs, id)
		case stateTrashed:
			f.trashedIDs = append(f.trashedIDs, id)
		}
	}
	sort.Strings(f.stagedIDs)
	sort.Strings(f.trashedIDs)
	if len(f.stagedIDs) == 0 {
		t.Logf("round %d: the kill landed after the commit; the round proved nothing", round)
		return f, false
	}
	if len(f.trashedIDs) == 0 {
		t.Errorf("round %d: the conclusive round holds no completed move; the restore "+
			"clause would pass vacuously", round)
	}
	// The shape the kill actually left, whatever the round had aimed at.
	f.shape = "place"
	for _, id := range f.stagedIDs {
		if objectInBasket(f, id) {
			f.shape = "basket"
			break
		}
	}
	t.Logf("round %d: killed between the phases (%s); %d staged, %d trashed, child output %q",
		round, f.shape, len(f.stagedIDs), len(f.trashedIDs), strings.TrimSpace(f.childOutput))
	return f, true
}

// crashWindowOpen is the witness condition (D4-12): a `staged` record and at least one
// completed move. wantBasket adds the shape-B condition (review 4a): the interrupted
// object is already in the basket under its id while its record still says staged â
// the gap between the rename and the committed append.
func crashWindowOpen(states map[string]string, uidDir string, wantBasket bool) bool {
	staged, trashed := 0, 0
	for _, s := range states {
		switch s {
		case stateStaged:
			staged++
		case stateTrashed:
			trashed++
		}
	}
	if staged == 0 || trashed == 0 {
		return false
	}
	if !wantBasket {
		return true
	}
	for id, s := range states {
		if s != stateStaged {
			continue
		}
		if _, err := lstatPath(filepath.Join(uidDir, id)); err == nil {
			return true
		}
	}
	return false
}

// readJournalStates is the witness's view of the journal: the last state of every id,
// unparsable lines skipped. A missing file is the run not being there yet, not an error.
func readJournalStates(uidDir string) (map[string]string, bool) {
	data, err := os.ReadFile(filepath.Join(uidDir, indexName))
	if err != nil {
		return nil, false
	}
	states := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		var rec struct {
			ID    string `json:"id"`
			State string `json:"state"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.ID == "" {
			continue // a line the child is still writing
		}
		states[rec.ID] = rec.State
	}
	return states, true
}

// readCrashJournal reads the journal of a killed run through the program's own reader:
// FR-44 â a journal a crash may have torn is still readable, malformed lines skipped.
func readCrashJournal(t *testing.T, uidDir string) (map[string]indexRecord, error) {
	t.Helper()
	fd, err := openatDir(atFDCWD, uidDir, false)
	if err != nil {
		return nil, err
	}
	defer closeFD(fd)
	var stderr bytes.Buffer
	return readIndex(fd, &stderr)
}

// verifyCrashInvariants is AC-14 read clause by clause against one conclusive round:
// every object accounted, `--fsck` classifying, `--restore` refusing (D3-1) and returning (D4-12).
func verifyCrashInvariants(t *testing.T, f crashFixture) {
	t.Helper()
	round := filepath.Base(f.dir)

	if problems := accountEveryObject(t, f); len(problems) > 0 {
		journal, _ := os.ReadFile(filepath.Join(f.uidDir, indexName))
		t.Errorf("round %s: %s\njournal:\n%s", round,
			strings.Join(problems, "; "), journal)
	}

	// The record-centric complement (review 4a): every record names one of the operands.
	for id, rec := range f.records {
		known := false
		for _, p := range f.operands {
			if string(rec.Src) == p {
				known = true
				break
			}
		}
		if !known {
			t.Errorf("round %s: the record %q names %q, an object this run never touched",
				round, id, rec.Src)
		}
	}

	// The blunt form of "Ð½Ð¸ Ð¾Ð´Ð½Ð¾Ð³Ð¾ Ð¾Ð±ÑÐµÐºÑÐ°, Ð¾ÑÑÑÑÑÑÐ²ÑÑÑÐµÐ³Ð¾ Ð²ÐµÐ·Ð´Ðµ": on place + in basket
	// is the operand count â nothing lost, nothing duplicated.
	entries, err := os.ReadDir(f.uidDir)
	if err != nil {
		t.Fatalf("round %s: read basket: %v", round, err)
	}
	inBasket := 0
	for _, e := range entries {
		if e.Name() != indexName {
			inBasket++
		}
	}
	onPlace := 0
	for _, p := range f.operands {
		if _, err := lstatPath(p); err == nil {
			onPlace++
		}
	}
	if onPlace+inBasket != len(f.operands) {
		t.Errorf("round %s: %d operands on place and %d in the basket, want %d total",
			round, onPlace, inBasket, len(f.operands))
	}

	// --fsck classifies the interrupted record (AC-14) and reports no `missing`. The
	// assertion is the exact finding line of that record (review 4a), not any staged line.
	stagedID := f.stagedIDs[0]
	code, fsckOut, fsckErr := runFrom(t, f.dir, "--fsck")
	if code == exitOK {
		t.Errorf("round %s: --fsck exited 0 on a basket with an interrupted record", round)
	}
	if want := "staged: " + quoteName(stagedID) + ": operation did not complete (state staged)"; !strings.Contains(fsckOut, want) {
		t.Errorf("round %s: --fsck did not report %q for the interrupted record: %s%s",
			round, want, fsckOut, fsckErr)
	}
	if strings.Contains(fsckOut, "missing:") {
		t.Errorf("round %s: --fsck reports a missing object after a crash: %s", round, fsckOut)
	}

	// --restore on the interrupted id refuses (D3-1) and moves nothing.
	before := objectLocation(t, f, stagedID)
	code, out, errOut := runFrom(t, f.dir, "--restore="+stagedID)
	if code == exitOK {
		t.Errorf("round %s: --restore accepted the interrupted record %q", round, stagedID)
	}
	if want := "operation did not complete (state staged), run --fsck"; !strings.Contains(out+errOut, want) {
		t.Errorf("round %s: --restore on %q did not give the D3-1 refusal %q: %s%s",
			round, stagedID, want, out, errOut)
	}
	if after := objectLocation(t, f, stagedID); after != before {
		t.Errorf("round %s: the refused --restore moved the object from %q to %q",
			round, before, after)
	}

	// --restore on every completed move returns the file; records re-read first.
	records, err := readCrashJournal(t, f.uidDir)
	if err != nil {
		t.Fatalf("round %s: re-read journal: %v", round, err)
	}
	for _, id := range f.trashedIDs {
		rec, ok := records[id]
		if !ok {
			t.Errorf("round %s: the completed record %q vanished from the journal", round, id)
			continue
		}
		if rec.State != stateTrashed {
			t.Errorf("round %s: the record %q ended in %q, want trashed", round, id, rec.State)
			continue
		}
		code, out, errOut := runFrom(t, f.dir, "--restore="+id)
		if code != exitOK {
			t.Errorf("round %s: --restore of completed move %q exited %d: %s%s",
				round, id, code, out, errOut)
			continue
		}
		src := string(rec.Src)
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Errorf("round %s: the restored object is not at %s: %v", round, src, err)
			continue
		}
		if want := f.payloads[src]; string(raw) != want {
			t.Errorf("round %s: the restored object holds %q, want %q", round, raw, want)
		}
	}
	t.Logf("round %s: accounted; %d completed moves restored, %d interrupted record refused",
		round, len(f.trashedIDs), len(f.stagedIDs))
}

// accountEveryObject checks the AC-14 invariant per operand: a record accounts for the
// object where it says; no record means the object never left its place.
func accountEveryObject(t *testing.T, f crashFixture) []string {
	t.Helper()
	var problems []string
	for _, p := range f.operands {
		rec, ok := recordForSrc(f.records, p)
		inPlace := false
		if _, err := lstatPath(p); err == nil {
			inPlace = true
		}
		switch {
		case !ok:
			if !inPlace {
				problems = append(problems, fmt.Sprintf(
					"the operand %s is nowhere: no record and not on its place", p))
			}
		case rec.State == stateTrashed:
			if !objectInBasket(f, string(rec.ID)) || inPlace {
				problems = append(problems, fmt.Sprintf(
					"the completed move of %s is not in the basket as %q (on place: %v)",
					p, rec.ID, inPlace))
			}
		case rec.State == stateStaged:
			inBasket := objectInBasket(f, string(rec.ID))
			if inPlace == inBasket {
				problems = append(problems, fmt.Sprintf(
					"the interrupted move of %s is on place (%v) and in the basket (%v) at the same time, or nowhere",
					p, inPlace, inBasket))
			}
		case rec.State == stateError:
			if !inPlace {
				problems = append(problems, fmt.Sprintf(
					"the record of %s says the move never happened (state error) but the object is not on its place", p))
			}
		default:
			problems = append(problems, fmt.Sprintf(
				"the record of %s ends in a state the crash cannot leave: %q", p, rec.State))
		}
	}
	return problems
}

// recordForSrc finds the record that accounts for one operand: the journal stores the
// source resolved, and the operands went over canonical, so the whole path is compared.
func recordForSrc(records map[string]indexRecord, src string) (indexRecord, bool) {
	for _, rec := range records {
		if string(rec.Src) == src {
			return rec, true
		}
	}
	return indexRecord{}, false
}

func objectInBasket(f crashFixture, id string) bool {
	_, err := lstatPath(filepath.Join(f.uidDir, id))
	return err == nil
}

// objectLocation says where the object of one record is: "place", "basket", or "nowhere".
func objectLocation(t *testing.T, f crashFixture, id string) string {
	t.Helper()
	for _, rec := range f.records {
		if string(rec.ID) != id {
			continue
		}
		inPlace := false
		if _, err := lstatPath(string(rec.Src)); err == nil {
			inPlace = true
		}
		inBasket := objectInBasket(f, id)
		switch {
		case inPlace && inBasket:
			return "both"
		case inPlace:
			return "place"
		case inBasket:
			return "basket"
		}
		return "nowhere"
	}
	return "no record"
}
