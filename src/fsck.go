package main

// --fsck (FR-56; AC-22): the basket checked against its own journal.
//
// This is the mode the whole journal design points at. --list shows what the basket
// holds, --restore and --purge act on one record at a time, and every one of them
// refuses a record it cannot honour with "run --fsck": the interrupted move (staged),
// the record whose object is gone, the state this program never writes. --fsck is the
// place that answers those questions, and FR-56 fixes what an answer costs: exit 0
// when the basket and the journal agree, exit 1 when anything at all is reported —
// including the basket it could not read, because "clean" is not what a silent exit
// means (rev.29).
//
// The check itself is read-only, and that is a rule of the mode and not an accident
// of the implementation: it opens the basket through openTrashDirsReadOnly, the same
// entry point --list and --dry-run use, which creates nothing, and reads the journal
// through the reader that skips malformed lines the way FR-44 requires. The only
// write the mode can make is the compaction of FR-45, and it happens only with
// --compact, only under the journal's flock, and only through the tmp+rename of
// fsckops.go. Without --compact the run leaves every byte of the basket as it found
// it, and a filesystem that never had a basket is told so and left alone (FR-50's
// rule, inherited).
//
// What counts as a discrepancy (D3-31) is five things, and the error record is the
// subtle one: `error` says the move did not happen, so the object's absence from the
// basket is the record's own content and not damage — but an `error` record with the
// object in the basket contradicts itself, and the owner of contradictions is --fsck
// (the §8 tail of 3b). The same is true of a `missing` record with the object back.

import (
	"fmt"
	"io"
	"sort"
)

// fsckFinding is one discrepancy of the report, in the shape D3-32 prints: the kind
// names what is wrong, the id names the object it is about.
type fsckFinding struct {
	kind string
	id   string
	text string
}

func (f fsckFinding) String() string {
	return fmt.Sprintf("%s: %s: %s", f.kind, quoteName(f.id), f.text)
}

// fsckMode runs the check. The order of work is the order the failures are reported
// in: the operands are refused before anything is opened (D3-38), an unreadable
// working directory or mount table before the basket, the basket before the journal,
// and the journal before the directory listing — the same order --list follows.
func fsckMode(o *options, _ io.Reader, stdout, stderr io.Writer) int {
	// D3-38: --fsck checks the basket of the filesystem the process stands on, and
	// there is no operand that could change that. One silently ignored operand would
	// be the "accepted and ignored" option this program refuses everywhere else
	// (FR-30, NFR-4), so the refusal is loud.
	if len(o.operands) > 0 {
		return reportError(newUsageError("--fsck takes no operands"), stderr)
	}

	cwd, err := workingDirectory()
	if err != nil {
		return reportError(fmt.Errorf("cannot read the working directory: %w", err), stderr)
	}
	view := newFSView(stderr)
	sel, err := view.rootOf(cwd)
	if err != nil {
		return reportError(err, stderr)
	}

	dirs, err := openTrashDirsReadOnly(sel.root)
	if err != nil {
		return reportError(err, stderr)
	}
	defer dirs.close()

	if dirs.absent {
		// A filesystem that never had a basket has nothing to check: that is the
		// absence of discrepancies, not a failure, and saying so costs one line
		// (the --purge precedent, D3-29).
		diagf(stderr, "nothing to check: %s does not exist", quoteName(dirs.uidPath))
		return exitOK
	}

	// The journal is opened for writing only when a rewrite was asked for, and only
	// when it exists: openIndex would create a journal that is not there, and a mode
	// whose whole job is reporting must not create the thing it reports on. With
	// --compact the lock is taken before the snapshot for the reason D3-22 gives:
	// the rewrite must act on the journal as it is at the moment of the swap, not on
	// a picture taken before someone else's move landed.
	var journal *indexJournal
	if o.compact {
		if _, statErr := fstatAt(dirs.uidFD, indexName); statErr == nil {
			journal, err = openIndex(dirs.uidFD, dirs.uid)
			if err != nil {
				return reportError(err, stderr)
			}
			defer journal.close()
		}
	}

	jl, err := readIndexLines(dirs.uidFD, stderr)
	if err != nil {
		// FR-56 rev.29: a journal that cannot be read is a report, not a silence.
		return reportError(err, stderr)
	}
	present, err := basketNames(dirs.uidFD)
	if err != nil {
		return reportError(err, stderr)
	}

	records := jl.records()
	findings := fsckFindings(records, present)
	// The report goes out before the rewrite: what the user reads is the state the
	// run found, and the compacted journal describes the state the run leaves.
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].id != findings[j].id {
			return findings[i].id < findings[j].id
		}
		return findings[i].kind < findings[j].kind
	})
	for _, f := range findings {
		fmt.Fprintln(stdout, f.String())
	}

	if o.compact && journal != nil {
		if err := compactIndex(dirs.uidFD, jl, records, present); err != nil {
			return reportError(err, stderr)
		}
	}
	return boolExit(len(findings) > 0 || jl.malformed > 0)
}

// fsckFindings compares the journal with the basket directory and returns every
// discrepancy (D3-31). Both reads are relative to the per-user descriptor, so nothing
// here walks a path (FR-27), and the id that reaches a message has passed usableObjectID
// in the reader, which is what makes quoteName in the report enough (NFR-8).
func fsckFindings(records map[string]indexRecord, present map[string]bool) []fsckFinding {
	var out []fsckFinding
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rec := records[id]
		switch rec.State {
		case stateStaged:
			// D3-1: a fact to show, not an error to overwrite. Whether the object
			// moved is answered by the missing mark below, and the staged record
			// stays until the user decides.
			out = append(out, fsckFinding{kind: "staged", id: id,
				text: "operation did not complete (state staged)"})
		case stateTrashed:
			if !present[id] {
				out = append(out, fsckFinding{kind: "missing", id: id,
					text: "the recorded object is not in the basket"})
			}
		case stateError:
			// The record says the object never moved, so its absence is the
			// record's content. Its presence is a contradiction (§8 tail of 3b).
			if present[id] {
				out = append(out, fsckFinding{kind: "conflict", id: id,
					text: "the record says the object was never moved (state error) but it is in the basket"})
			}
		case stateMissing:
			// The mirror of the case above: the record says the object is gone
			// and the directory says it is here.
			if present[id] {
				out = append(out, fsckFinding{kind: "conflict", id: id,
					text: "the record says the object is gone (state missing) but it is in the basket"})
			}
		case stateRestored, statePurged:
			// Settled history: true statements about objects that are gone by
			// the program's own account. Not discrepancies.
		default:
			// A state this program never writes. The record is kept (D3-33) and
			// reported here, because a journal line nobody can name is exactly
			// what --fsck exists to find.
			out = append(out, fsckFinding{kind: "unknown", id: id,
				text: fmt.Sprintf("unknown state %s in the index", quoteName(rec.State))})
		}
	}
	// An object in the basket is an orphan when no record accounts for it: no record
	// at all, or a settled one (restored/purged say the object is gone by the
	// program's account, so an object here is unaccounted — L-3). A record in any
	// other state, including one with a state this program does not know, names the
	// object and is not an orphan (§8 tail: --list learned the same rule in D3-37).
	for name := range present {
		rec, ok := records[name]
		if !ok {
			out = append(out, fsckFinding{kind: "orphan", id: name,
				text: "an object in the basket has no record in the index"})
			continue
		}
		if rec.State == stateRestored || rec.State == statePurged {
			out = append(out, fsckFinding{kind: "orphan", id: name,
				text: "an object in the basket whose record is settled (" + rec.State + ")"})
		}
	}
	return out
}
