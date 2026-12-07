package main

// --restore (FR-52, FR-53, FR-54; AC-20): bring an object back out of the basket.
//
// This is the first mode that creates a file at a path read out of index.jsonl rather than
// one given on the command line, so the file is split along that line: the selection here
// is read-only, and the one write per record lives in restoreops.go, where the destructive
// surface of the mode is a short list a reviewer can read at once (NFR-4).
//
// What a record is allowed to say, and what it is not:
//
//   - `src` is a target only if it is absolute. FR-41 promises an absolute path with the
//     directory part resolved, so an empty or a relative one is damage, and resolving it
//     against the working directory would move the object to wherever the person happened
//     to be standing (D3-10, D3-12 — the same silent swap of coordinates that made the
//     `$PWD` major of 3a).
//   - the object has to be in the basket. A `trashed` record whose object is gone is
//     `missing`; `--list` says so, and restoring it would create a file out of a sentence.
//   - the record does not get to restate `mode` or `mtime` onto the object. A rename moves
//     the same inode, so both come back exactly as they left, which is what AC-20 asks for.
//     Applying the recorded mode on top of that would chmod the user's file because a line
//     of text says so, and the journal is a file that gets edited (L-22). There is also no
//     mtime to apply: FR-41 records `utc`, the time of the trashing, not the modification
//     time of the object.

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// restoreItem is one record chosen for restoration, with the directory's answer about the
// object it describes. `present` is the point of the field: the journal and the basket
// disagree exactly as often as the journal is wrong, and the write has to act on the
// directory.
type restoreItem struct {
	rec     indexRecord
	present bool
}

// restoreFailure is a per-record error (FR-53): the message names the id, the remaining
// records are still processed, and the exit code says that not everything asked for was
// done. It is a type rather than a formatted string because reportError prints the
// try-help line, and a record that cannot be honoured is not a mistake in the command line.
type restoreFailure struct {
	id     string
	reason string
}

func (e *restoreFailure) Error() string {
	return fmt.Sprintf("cannot restore %s: %s", quoteName(e.id), e.reason)
}

// restoreMode resolves the filesystem, reads the journal and the basket, selects what the
// command line asked for, and hands each record to the write side.
func restoreMode(o *options, _ io.Reader, stdout, stderr io.Writer) int {
	// An option given with an empty value is not an option left out (D3-11): --path= would
	// select nothing while looking like a selection, and --to= would name the empty string
	// as a directory. X-25 refuses an empty value for the same reason in --state and --fs.
	optEmpty := map[string]string{"--path": o.path, "--to": o.to}
	for _, id := range []string{"--path", "--to"} {
		if o.value(id) && optEmpty[id] == "" {
			return reportError(newUsageError("option '%s' requires an argument", id), stderr)
		}
	}

	// The filesystem whose basket is restored from. --fs belongs to --list (FR-50), so the
	// working directory is the only anchor here, and it is the kernel's path rather than
	// $PWD for the reason L-15 gives: the basket is chosen by the object the process is
	// standing on, not by the text the shell left in the environment.
	cwd, err := workingDirectory()
	if err != nil {
		return reportError(fmt.Errorf("cannot read the working directory: %w", err), stderr)
	}
	view := newFSView(stderr)
	sel, err := view.rootOf(cwd)
	if err != nil {
		return reportError(err, stderr)
	}

	// Opened through the read-only entry point on purpose. It is the one that does not
	// create a basket: --restore must not build the directory it was only asked to read
	// from, and an absent basket means there is nothing to restore rather than that the
	// user wants one. The descriptors it returns are enough for the write side too, since
	// a rename needs a reference to the source directory rather than a writable one, and
	// FR-26's checks on the way are the same ones a move gets.
	dirs, err := openTrashDirsReadOnly(sel.root)
	if err != nil {
		return reportError(err, stderr)
	}
	defer dirs.close()

	records := map[string]indexRecord{}
	present := map[string]bool{}
	if !dirs.absent {
		records, err = readIndex(dirs.uidFD, stderr)
		if err != nil {
			return reportError(err, stderr)
		}
		present, err = basketNames(dirs.uidFD)
		if err != nil {
			return reportError(err, stderr)
		}
	}

	items, unknown, unmatchedPaths := selectRestoreItems(records, present, o)

	// FR-52's own sentence, and only for a line that named no selector at all. A selector
	// that matched nothing is a different case: --all on an empty basket is a complete
	// answer, not a syntax problem (D3-17).
	if len(o.operands) == 0 && len(o.ids) == 0 && !o.all && !o.value("--path") {
		return reportError(fmt.Errorf("--restore requires an id, a path or --all"), stderr)
	}

	if o.all && len(items) == 0 && len(unknown) == 0 && len(unmatchedPaths) == 0 {
		// One line, not silence, for both shapes of an empty basket, because "nothing to
		// restore" and "I did not understand you" must not sound alike — and the same exit 0,
		// because --all names a scope rather than an object and an empty scope is a complete
		// answer (D3-17). The sentence differs where the fact differs: the first says there is
		// no basket to read, the second that the basket is there and holds no live entry to
		// bring back. Neither creates the basket it was only asked about. The word is "entry"
		// and not "object": the basket may hold a file whose record is settled (an orphan,
		// which --list shows), and claiming it holds no objects contradicted that line (D3-29).
		if dirs.absent {
			diagf(stderr, "nothing to restore: %s does not exist", quoteName(dirs.uidPath))
		} else {
			diagf(stderr, "nothing to restore: %s holds no live entry", quoteName(dirs.uidPath))
		}
		return exitOK
	}

	failed := 0
	// A path selector that matched nothing is a failure (D3-17): the line named something
	// concrete, the way an id does, and silence would leave the user to find out that
	// nothing came back. --all is the opposite case — it names a scope rather than an
	// object, and an empty scope is a complete answer — which is why the absent basket
	// above exits 0 with one line.
	for _, line := range unmatchedPaths {
		diagf(stderr, "%s", line)
		failed++
	}
	// An id the journal does not hold is answered per record rather than by stopping the
	// run: the user who typed three ids wants three answers, not the first one.
	for _, id := range unknown {
		diagf(stderr, "%s", (&restoreFailure{id: id, reason: unknownIDReason(id)}).Error())
		failed++
	}
	if len(items) == 0 {
		return boolExit(failed > 0)
	}

	journal, err := openIndex(dirs.uidFD, dirs.uid)
	if err != nil {
		return reportError(err, stderr)
	}
	defer journal.close()

	// The selection above came from a snapshot taken before this lock existed, and a parallel
	// command could have changed the basket inside that window. The move re-reads the journal
	// under the lock for the same reason (FR-32's collision retry re-checks the basket after
	// taking it), and a mode that writes cannot be the one that skips the rule: acting on
	// stale knowledge here would move whatever now holds the name of a record that has since
	// been restored. So the journal and the basket are read again under the lock and every
	// selection is re-resolved against what is there now (D3-22). Diagnostics are not printed
	// twice — the read above already told the user what is wrong with the file.
	live, rereadErr := readIndex(dirs.uidFD, io.Discard)
	if rereadErr != nil {
		return reportError(fmt.Errorf("cannot read %s under the lock: %w",
			quoteName(dirs.uidPath+"/"+indexName), rereadErr), stderr)
	}
	nowPresent, presentErr := basketNames(dirs.uidFD)
	if presentErr != nil {
		return reportError(fmt.Errorf("cannot read %s under the lock: %w",
			quoteName(dirs.uidPath), presentErr), stderr)
	}
	var lost []string
	items, lost = refreshSelection(items, live, nowPresent)
	for _, id := range lost {
		diagf(stderr, "%s", (&restoreFailure{id: id, reason: unknownIDReason(id)}).Error())
		failed++
	}

	for _, it := range items {
		if err := restoreOne(it, dirs, journal, o); err != nil {
			var f *restoreFailure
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

// refreshSelection re-resolves the selection against a snapshot taken under the journal lock
// (D3-22). The ids are what the user asked for and are not chosen again here — only what each
// of them turns out to be. A record the journal no longer holds is reported as the unknown id
// it now is, because that is the truth about the basket now; every other record is handed to
// the write side as the fresh one, so the state gate judges the current journal rather than
// the memory of a command that started before it changed. That is what closes the window
// where an object was restored by something else and the name was then taken by a new object:
// the fresh record says `restored`, and a settled record is refused.
func refreshSelection(items []restoreItem, records map[string]indexRecord,
	present map[string]bool) ([]restoreItem, []string) {

	refreshed := make([]restoreItem, 0, len(items))
	var lost []string
	for _, it := range items {
		id := string(it.rec.ID)
		rec, ok := records[id]
		if !ok {
			lost = append(lost, id)
			continue
		}
		it.rec = rec
		it.present = present[id]
		refreshed = append(refreshed, it)
	}
	return refreshed, lost
}

// unknownIDReason is the answer to an id the journal does not hold. An id never contains a
// separator, so a name that does could not have been an id at all: the mistake it prevents is
// the mirror image of the one the operand hint covers — a path typed into the = slot
// (FR-52, rev.35). The hint costs one line only in the case where the name could not be an id.
func unknownIDReason(id string) string {
	if strings.Contains(id, "/") {
		return "no such entry in the basket; ids never contain '/', write the path as an operand"
	}
	return "no such entry in the basket"
}

// boolExit turns "something failed" into the pair of codes the program uses (FR-7).
func boolExit(failed bool) int {
	if failed {
		return exitFailure
	}
	return exitOK
}

// selectRestoreItems turns the command line into the records to restore (FR-52). Ids arrive
// as --restore=<id>, source paths as operands (and in --path), and --all names the whole
// basket. Within each kind the selectors are a union rather than a precedence: `--all
// notes.txt` is one selection written twice, and `--path=notes.txt notes.txt` names one place
// once. Ids and path operands do not mix, and combinations.go has already refused a line
// that tries (rev.35). The second result lists the ids that named no record; the third is the
// sentence to report for each path selector that matched nothing (D3-21), which the caller
// prints as a failure of its own.
func selectRestoreItems(records map[string]indexRecord, present map[string]bool,
	o *options) ([]restoreItem, []string, []string) {

	var items []restoreItem
	var unknown []string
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
		items = append(items, restoreItem{rec: rec, present: present[id]})
	}

	for _, id := range o.ids {
		add(id)
	}

	// The path selectors, --path first and then the operands in the order they were
	// typed. The same path written twice selects once and answers once: a value and an
	// operand that resolve to one path are one question about one place.
	type pathSelector struct {
		typed     string
		resolved  string
		byOperand bool
	}
	var selectors []pathSelector
	seenPath := map[string]bool{}
	addSelector := func(value string, byOperand bool) {
		resolved := resolveSourceFilter(value)
		if seenPath[resolved] {
			return
		}
		seenPath[resolved] = true
		selectors = append(selectors, pathSelector{typed: value, resolved: resolved, byOperand: byOperand})
	}
	if o.value("--path") {
		addSelector(o.path, false)
	}
	for _, op := range o.operands {
		addSelector(op, true)
	}

	var unmatched []string
	for _, sel := range selectors {
		pathMatches, pathRecords := 0, 0
		for id, rec := range records {
			// A settled record describes an object that already left. Selecting it by
			// source path would answer a question about history with an attempt to write,
			// and the object at that path today is usually a different object. It is still
			// counted, because the answer the user gets when nothing was selected depends on
			// whether the journal ever heard of that path.
			if samePathOrInside(string(rec.Src), sel.resolved) {
				pathRecords++
				if !liveRecordState(rec.State) {
					continue
				}
				pathMatches++
				add(id)
			}
		}
		if pathMatches > 0 {
			continue
		}
		// The two ways of selecting nothing get different sentences (D3-21). The value is
		// reported as resolved rather than as typed, because that is what was compared and
		// what the user has to be able to check against the listing.
		line := "no entry recorded from " + quoteName(sel.resolved)
		if pathRecords > 0 {
			line = "every entry recorded from " + quoteName(sel.resolved) + " has already been restored"
		} else if sel.byOperand {
			// The old spelling of an id was the operand (FR-52 before rev.35), and it is
			// what --list prints. Saying so costs one clause and is said only when the
			// operand is exactly an id the journal holds, so a mistyped path keeps the
			// plain line.
			if _, ok := records[sel.typed]; ok {
				line += "; to restore by id, write --restore=<id>"
			}
		}
		unmatched = append(unmatched, line)
	}

	if o.all {
		for id, rec := range records {
			if liveRecordState(rec.State) {
				add(id)
			}
		}
	}

	// Bytewise by id: a run that restores forty objects does them in the order the listing
	// would have shown them, and the first failure it reports is the first in that order.
	sort.Slice(items, func(i, j int) bool { return string(items[i].rec.ID) < string(items[j].rec.ID) })
	sort.Strings(unknown)
	return items, unknown, unmatched
}

// samePathOrInside is --path's matching rule: the value names one object, or the directory a
// group of objects was trashed from. The comparison is on whole components rather than on
// strings, which is the rule M44 protects for the listing scope too: /srv/.trash2 must not
// read as being inside /srv/.trash, and a prefix test is what makes it look that way.
func samePathOrInside(path, root string) bool {
	if root == "" || path == "" {
		return false
	}
	if path == root {
		return true
	}
	if root == "/" {
		return strings.HasPrefix(path, "/")
	}
	return strings.HasPrefix(path, root+"/")
}

// liveRecordState is --list's definition of a record that still accounts for an object
// (L-3), reached through this one function so that the two modes cannot drift apart: a
// state --list would show is a state --restore is asked about, and a state neither can name
// belongs to --fsck.
func liveRecordState(state string) bool {
	return state == stateStaged || state == stateTrashed || state == stateError
}

// resolveSourceFilter puts the value of --path and of a path operand into the form a record
// holds. FR-41 stores the source with its directory part resolved and its last component as
// written, so a filter compared as text would miss the object the user is asking for
// whenever the path they typed passes through a symlink. Resolving it the way a move
// resolves an operand (L-10) makes both sides speak the same language; a bare name is
// resolved against the working directory, which is the point of `trash --restore notes.txt`.
// A directory that cannot be opened leaves the value as written: the filter then matches
// nothing, and "no such entry" is the honest answer about a path that does not exist.
func resolveSourceFilter(path string) string {
	dir, name := splitOperand(path)
	if name == "" {
		return path
	}
	fd, err := openatDir(atFDCWD, dir, false)
	if err != nil {
		return path
	}
	defer closeFD(fd)
	if name == "." || name == ".." {
		// The last component is a directory in the kernel's sense, not an object name.
		// Opening it is what resolves it; joining it would leave `<dir>/.`, which matches
		// nothing that lives inside `<dir>` and makes `--restore .` name the wrong thing.
		sub, err := openatDir(fd, name, false)
		if err != nil {
			return path
		}
		defer closeFD(sub)
		resolved, err := resolvedFDPath(sub)
		if err != nil {
			return path
		}
		return resolved
	}
	resolved, err := resolvedFDPath(fd)
	if err != nil {
		return path
	}
	return joinOperandPath(resolved, name)
}

// isRootedPath is the difference between a path and a sentence about a path: FR-41 records
// an absolute one, and anything else is only usable with --to.
func isRootedPath(p string) bool { return strings.HasPrefix(p, "/") }
