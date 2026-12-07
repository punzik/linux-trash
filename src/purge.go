package main

// --purge (FR-55, FR-54; AC-21): take objects out of the basket for good.
//
// This is the first mode that removes anything, so the file is split along that line the
// way 3b split --restore: what the run decided to do lives here, and the one place where a
// name leaves the filesystem lives in purgeops.go (NFR-4, D3-5). A reviewer reading this
// file sees the selection, the snapshot and the question; a reviewer reading purgeops.go
// sees what the run was allowed to do, and it fits on one screen.
//
// The order of steps is a rule rather than a preference (D3-22, D3-4):
//
//	openIndex (takes the flock) -> readIndex -> basketNames -> selection -> the question ->
//	unlinkat -> fsync of the basket directory -> append(state=purged)
//
// The journal is opened before the question and stays open through the deletions. Holding
// the lock across the question is what makes the numbers the user answers about the numbers
// that get deleted: a run that asked about a snapshot and then removed whatever held those
// names a moment later would be answering a question about a basket that no longer exists.
// Between unlinkat and the purged record a crash leaves the record `trashed` with no object
// behind it, which is what --fsck reports as `missing` (D3-4). The other order would leave
// an object deleted and a record saying it could be restored, and D-10 settled that
// indeterminacy resolves towards the user seeing the truth.
//
// What a record is allowed to say here, and what it is not:
//
//   - only `trashed` is purged. `staged` is a move that did not complete, `error` is a move
//     that did not happen, `restored` and `purged` are settled, and a state this program
//     never writes belongs to --fsck. Every one of them is refused with the reason the
//     record is not a purge instruction: writing on the strength of a record that describes
//     something else is how a damaged journal becomes a damaged filesystem.
//   - a `trashed` record whose object is already gone is purged like any other (D3-25). The
//     record is what is being removed, and leaving it behind would make --fsck the mandatory
//     sequel to every clean-up. It counts as an object in the question and contributes no
//     bytes, because there are none to promise (D3-24, rev.30).
//   - the id that reaches unlinkat comes from the record, never from the operand. readIndex
//     refuses a record whose id cannot name an object (usableObjectID), so the name has
//     passed the one gate that decides it; checking `.`/`..`/`/` again at the point of
//     deletion would be a second source of truth, and a second source of truth is how the
//     two come to disagree about what is being removed (§3c).

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// purgeItem is one record chosen for deletion, with the basket's answer about the object it
// describes. `present` is the point of the field: the journal and the basket disagree exactly
// as often as the journal is wrong, and the removal has to act on the directory.
type purgeItem struct {
	rec     indexRecord
	present bool
}

// purgeFailure is a per-record error: the message names the id, the remaining records are
// still processed, and the exit code says that not everything asked for was done. It is a
// type rather than a formatted string because reportError prints the try-help line, and a
// record that cannot be honoured is not a mistake in the command line.
type purgeFailure struct {
	id     string
	reason string
}

func (e *purgeFailure) Error() string {
	return fmt.Sprintf("cannot purge %s: %s", quoteName(e.id), e.reason)
}

// olderThanUnits is the value list of FR-55 in the shape argmatch prints. The value is a
// pattern rather than a closed set of names, so the group names the pattern; X-25's rule for
// option values applies to it unchanged — the whole value, written out, no abbreviation.
var olderThanUnits = [][]string{
	{"<N>d", "<N>h", "<N>m"},
}

// purgeMode resolves the filesystem, reads the journal and the basket under the lock,
// selects what the command line asked for, asks the one question D3-3 defines, and hands
// each record to the write side.
func purgeMode(o *options, stdin io.Reader, stdout, stderr io.Writer) int {
	// An option given with an empty value is not an option left out (D3-11): --older-than=
	// would select everything while looking like a filter, and X-25 refuses an empty value
	// for the same reason --state= is refused.
	if o.value("--older-than") {
		if o.older == "" {
			return reportError(newUsageError("option '--older-than' requires an argument"), stderr)
		}
		if _, ok := parseOlderThan(o.older); !ok {
			return reportError(newArgmatchError("invalid", o.older, "--older-than",
				olderThanUnits), stderr)
		}
	}

	// FR-55's own sentence, and only for a line that named no selector at all: a selector
	// that matched nothing is a different case, and an empty scope is a complete answer
	// rather than a syntax problem (D3-17, the same rule --restore follows).
	if len(o.operands) == 0 && !o.all && !o.value("--older-than") {
		return reportError(newUsageError("--purge requires an id, --all or --older-than"), stderr)
	}

	// The filesystem whose basket is purged. --fs belongs to --list (FR-50), so the working
	// directory is the only anchor here, and it is the kernel's path rather than $PWD for the
	// reason L-15 gives: the basket is chosen by the object the process is standing on.
	cwd, err := workingDirectory()
	if err != nil {
		return reportError(fmt.Errorf("cannot read the working directory: %w", err), stderr)
	}
	view := newFSView(stderr)
	sel, err := view.rootOf(cwd)
	if err != nil {
		return reportError(err, stderr)
	}

	// Opened through the read-only entry point, and that is the point: --purge must not
	// create the basket it was asked to empty, and an absent basket means there is nothing
	// to purge rather than that the user wants one. Deletion needs write permission on the
	// directory, which the kernel checks at unlinkat; the descriptor this returns is the one
	// every removal is relative to, so nothing here resolves a path through the filesystem
	// again (NFR-3).
	dirs, err := openTrashDirsReadOnly(sel.root)
	if err != nil {
		return reportError(err, stderr)
	}
	defer dirs.close()

	if dirs.absent {
		diagf(stderr, "nothing to purge: %s does not exist", quoteName(dirs.uidPath))
		return exitOK
	}

	journal, err := openIndex(dirs.uidFD, dirs.uid)
	if err != nil {
		return reportError(err, stderr)
	}
	defer journal.close()

	records, err := readIndex(dirs.uidFD, stderr)
	if err != nil {
		return reportError(err, stderr)
	}
	present, err := basketNames(dirs.uidFD)
	if err != nil {
		return reportError(err, stderr)
	}

	items, unknown, damaged := selectPurgeItems(records, present, o, trashTime())

	// An id the journal does not hold is answered per record rather than by stopping the run:
	// the user who typed three ids wants three answers, not the first one.
	failed := 0
	for _, id := range unknown {
		diagf(stderr, "%s", (&purgeFailure{id: id, reason: unknownBasketIDReason(id)}).Error())
		failed++
	}
	// A recorded time that cannot be read is damage, and damage is reported rather than
	// guessed at (D3-26). The record is not selected by --older-than, because "unreadable
	// therefore old enough" would delete objects on a guess.
	for _, id := range damaged {
		diagf(stderr, "index: %s has a recorded time that cannot be read; --older-than cannot judge it",
			quoteName(id))
	}

	if len(items) == 0 {
		switch {
		case o.all:
			// One line, not silence, for an empty scope: "nothing to purge" and "I did not
			// understand you" must not sound alike, and both exit 0 — a scope names a region
			// rather than an object, and an empty region is a complete answer (D3-17). The
			// word is "entry", not "object": the basket may hold a file whose record is
			// settled, and --list would have shown it a second ago (D3-29).
			diagf(stderr, "nothing to purge: %s holds no live entry", quoteName(dirs.uidPath))
		case o.value("--older-than"):
			// D3-29: a filter that named nothing is not an empty basket. "holds no objects"
			// there contradicted the line --list had just shown, so the answer names the
			// filter that selected nothing.
			diagf(stderr, "nothing to purge: no entry older than %s", o.older)
		}
		return boolExit(failed > 0)
	}

	// A signal ends the run the way it ends the removal path (FR-37): the question of D3-3
	// blocks on stdin, and a caught signal does not interrupt a blocked read on its own, so
	// the handler has to be up before the question and stay up through the deletions.
	stop := installStopSignal()
	defer stop.release()

	// D3-3: one question for the whole run, with the count and the size, and not one question
	// per file — `-i` already asks per object, and a second question of the same shape would
	// make either of them useless. The answer is read by the same yesno as every other
	// question of the program, whose default is "no".
	//
	// D3-28: the state gate runs before the question, so the question promises only what the
	// run will do. A record it refuses is answered on stderr by the loop below, and a
	// selection it refuses entirely has nothing to ask about: "purge 0 objects?" would be a
	// question whose only honest answer is no, and asking it would also turn a run with
	// nothing to delete into a non-TTY refusal instead of the reason the record stays.
	deletable := make([]purgeItem, 0, len(items))
	for _, it := range items {
		if purgeableState(it) == nil {
			deletable = append(deletable, it)
		}
	}

	if !o.ignoreMissingFiles && len(deletable) > 0 {
		code, proceed := purgeConfirm(o, stdin, deletable, stop, stderr)
		if !proceed {
			return code
		}
	}

	for _, it := range items {
		// The same rule the operand loop follows: a signal that arrived while an object was
		// being removed stops the run after that object rather than in the middle of it.
		if stop.stopped() {
			return exitSignal
		}
		if err := purgeOne(it, dirs, journal); err != nil {
			var f *purgeFailure
			if !errors.As(err, &f) {
				// A failure of the run rather than of one record — a journal that will not
				// take a line, a descriptor that went away. It will fail the same way for
				// every remaining object, and repeating it forty times hides its size.
				return reportError(err, stderr)
			}
			diagf(stderr, "%s", err.Error())
			failed++
		}
	}
	return boolExit(failed > 0)
}

// purgeConfirm asks D3-3's question and reports what the run ends with. The three ways of
// not getting a "yes" are three different endings, and taking them apart here is what keeps
// an answer of "no" (the run did not happen, exit 0) apart from a refusal (nothing could be
// asked, exit 1) and a signal (the run was stopped, exit 130).
func purgeConfirm(o *options, stdin io.Reader, items []purgeItem, stop *stopSignal, stderr io.Writer) (int, bool) {
	// FR-55 without -f: there is nobody to ask, and the answer has to be a refusal rather
	// than a deletion or a silence. D-21 settled this, and AC-21 pins it: exit 1, files
	// intact. The message names the option that changes the answer, the way every other
	// refusal of this program does ("destination exists (use -f)").
	if !stdinIsTTY(stdin) && !o.presumeInputTTY {
		diagf(stderr, "refusing to purge: stdin is not a terminal (use -f)")
		return exitFailure, false
	}

	p := newPrompter(o, stdin, stderr)
	// The question blocks on stdin, and a caught signal does not interrupt a blocked read on
	// its own: without this the run sat at the question through Ctrl-C and deleted the objects
	// when an answer arrived afterwards. The handler belongs to the run, not to the question.
	p.stop = stop.fire

	proceed, err := p.question(purgeQuestion(items))
	if err != nil {
		// The question could not be printed. That is not an answer, so nothing is removed
		// and the run says so rather than continuing as if it had asked.
		diagf(stderr, "%v", err)
		return exitFailure, false
	}
	if !proceed {
		if stop.stopped() {
			// The run was stopped at the question, so it never happened: exit 130 says so
			// rather than the 0 of an answered "no".
			return exitSignal, false
		}
		// "no" is not a failure: nothing was wrong with the run, the user just did not say
		// yes, and the exit code says so (FR-13's rule, which D3-3 takes over).
		return exitOK, false
	}
	return exitOK, true
}

// purgeQuestion is the wording of D3-3: how many objects and how many bytes, with the
// records that have no object marked separately. They are counted because a record is what
// is being removed, and they carry no bytes because promising to free what is already gone
// would be a lie in the one line a person answers (D3-24, rev.30).
func purgeQuestion(items []purgeItem) string {
	objects := len(items)
	missing := 0
	var bytes int64
	for _, it := range items {
		if !it.present {
			missing++
			continue
		}
		bytes += it.rec.Size
	}
	text := fmt.Sprintf("purge %d object", objects)
	if objects != 1 {
		text += "s"
	}
	if missing > 0 {
		text += fmt.Sprintf(" (%d of them missing)", missing)
	}
	return fmt.Sprintf("%s, %d byte%s", text, bytes, pluralSuffix(bytes))
}

// pluralSuffix is the ending the count selects, in the voice the other question of the
// program uses (onceQuestion pluralises its count the same way).
func pluralSuffix(n int64) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// selectPurgeItems turns the command line into the records to purge (FR-55). The selectors
// are a union rather than a precedence, the way --restore's are: `--all <id>` is one
// selection written two ways, and an id named next to --all names an object the selection
// already holds. The second result lists the operands that named no record; the third lists
// the records whose recorded time cannot be read, which --older-than refuses to judge.
func selectPurgeItems(records map[string]indexRecord, present map[string]bool,
	o *options, now time.Time) ([]purgeItem, []string, []string) {

	var items []purgeItem
	var unknown []string
	var damaged []string
	seen := map[string]bool{}
	add := func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		rec, ok := records[id]
		if !ok {
			unknown = append(unknown, id)
			return
		}
		items = append(items, purgeItem{rec: rec, present: present[string(rec.ID)]})
	}

	// An operand names a record whatever its state turns out to be: the refusal belongs to
	// the state gate in purgeops.go, which can say why this record is not a purge
	// instruction. A selector, by contrast, names a region and takes only what is in it.
	for _, op := range o.operands {
		add(op)
	}

	if o.all {
		// D3-28: --all names every live record, the way --restore --all does (D3-16). A record
		// the gate cannot purge is selected anyway and answered on stderr with its reason,
		// instead of disappearing from the run in silence: a mode that skips the user's
		// objects without a word is the shape 3a already knew as a major.
		for id, rec := range records {
			if liveRecordState(rec.State) {
				add(id)
			}
		}
	}

	if o.value("--older-than") {
		// The value was already checked by the parser's own rule (X-25) before anything was
		// opened, so a failure here would mean the check was skipped; refusing the record is
		// the answer that cannot delete on a guess.
		dur, ok := parseOlderThan(o.older)
		if !ok {
			return items, unknown, damaged
		}
		cutoff := now.Add(-dur)
		for id, rec := range records {
			if !liveRecordState(rec.State) {
				continue
			}
			when, err := time.Parse(time.RFC3339, rec.UTC)
			if err != nil {
				// D3-26: a damaged record is not "old enough". --all takes it, because --all
				// names the region and does not judge ages; --older-than reports it instead.
				damaged = append(damaged, id)
				continue
			}
			if when.Before(cutoff) {
				add(id)
			}
		}
	}

	// Bytewise by id: a run that purges forty objects does them in the order the listing
	// would have shown them, and the first failure it reports is the first in that order.
	sort.Slice(items, func(i, j int) bool { return string(items[i].rec.ID) < string(items[j].rec.ID) })
	sort.Strings(unknown)
	sort.Strings(damaged)
	return items, unknown, damaged
}

// parseOlderThan reads the value of --older-than: FR-55 allows exactly three units, and the
// whole value has to be written out (X-25). A value that cannot be read is refused by the
// caller with argmatch's own wording rather than turned into a duration of zero, because a
// filter that silently selects everything is the one answer a user did not ask for.
func parseOlderThan(value string) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	unit := value[len(value)-1]
	digits := value[:len(value)-1]
	if digits == "" {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0, false
	}
	d := time.Duration(n)
	if d < 0 { // the number does not fit a Duration: it is not a duration this program has
		return 0, false
	}
	switch unit {
	case 'd':
		hours := d * 24
		if hours/24 != d { // overflowed: refusing is honest, guessing is not
			return 0, false
		}
		return hours * time.Hour, true
	case 'h':
		d := d * time.Hour
		if int64(d)/int64(time.Hour) != int64(n) {
			return 0, false
		}
		return d, true
	case 'm':
		d := d * time.Minute
		if int64(d)/int64(time.Minute) != int64(n) {
			return 0, false
		}
		return d, true
	}
	return 0, false
}

// unknownBasketIDReason is the answer to an operand the journal does not hold. It says what
// --purge selects, because the mistake it prevents is the common one: --list takes a source
// path as an operand and finds the object (FR-50), while --purge takes an id (FR-55), so the
// argument that worked a moment ago now names nothing. The hint costs one line only in the
// case where the argument could not have been an id: an id is one name, never a path.
func unknownBasketIDReason(id string) string {
	if strings.Contains(id, "/") {
		return "no such entry in the basket; --purge selects ids, use --list to find them"
	}
	return "no such entry in the basket"
}

// purgeableState answers what the journal says about the object. Only `trashed` is a record
// of an object that is in the basket; every other state is answered with the reason the
// record is not a purge instruction, because acting on the strength of a record that
// describes something else is how a damaged journal becomes a damaged filesystem (D3-14,
// the same rule --restore follows).
func purgeableState(it purgeItem) error {
	rec := it.rec
	switch rec.State {
	case stateStaged:
		// D3-1: the move was journalled and did not complete. Whether the object moved is a
		// fact about the basket that --fsck is written to settle; --purge has no mandate to
		// guess it, and guessing here would delete an object whose location is unknown.
		return errors.New("operation did not complete (state staged), run --fsck")
	case stateError:
		// FR-42: the record says the move did not happen. The object never entered the
		// basket, so there is nothing here to take away.
		return errors.New("the object was never moved (state error)")
	case stateRestored:
		return errors.New("the object was already restored")
	case statePurged:
		return errors.New("the object was already purged")
	case stateMissing:
		// Reachable only once --fsck writes it (§8), and the answer is about the object
		// rather than the state: the record is true and there is nothing to remove.
		return fmt.Errorf("the object is not in the basket (state %s)", stateMissing)
	case stateTrashed:
		return nil
	default:
		// A state this program never writes. --list shows such a record as an orphan (L-3);
		// purging it would take the word of a journal line nobody can name.
		return fmt.Errorf("unknown state %s in the index, run --fsck", quoteName(rec.State))
	}
}
