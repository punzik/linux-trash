package main

// The write side of --fsck: the journal line reader it reports from, and the
// compaction of FR-45 that --fsck --compact performs. Everything that rewrites the
// journal lives in this file, for the reason purgeops.go gives for --purge: the
// destructive surface of the mode is a short list a reviewer can read at once (NFR-4),
// and the primitives themselves stay in sys_linux.go next to the other syscalls.
//
// The order of the compaction is FR-45's and it is not negotiable:
//
//	flock (via openIndex) -> snapshot -> tmp -> fsync tmp -> rename -> fsync dir
//
// The rename is the commit point: before it the old journal is intact and a crash
// loses nothing but the temporary file, after it the new one is and the only thing a
// crash can leave is a directory flush away (and the message below says so). The
// temporary file is created with O_EXCL and never replaces anything by itself, so the
// one place where this program overwrites a destination by design is that single
// rename, audited by the rule of D3-35.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"syscall"
)

// compactTmpName is the temporary file of one compaction, next to the journal it
// replaces. The name is fixed rather than random on purpose: a leftover of an
// interrupted compaction then has a name the next run can find and remove, instead of
// accumulating under unique names nobody will ever clean (D3-34).
const compactTmpName = "index.jsonl.compact"

// journalLine is one line of the journal as the reader saw it: the text as it is on
// disk and the record it parsed into. Only lines that parsed are kept — the malformed
// ones are counted and dropped, the way readIndex skips them — and the text travels
// with the record because --fsck --compact keeps what it keeps byte for byte (D3-33):
// a re-encode would normalize the journal through encoding/json even where nothing was
// wrong with the line.
type journalLine struct {
	text string
	rec  indexRecord
	// noNewline is set on the last line of a journal whose final line had no
	// trailing newline. The compaction writes lines back as they were, and a
	// newline this journal never had must not appear: AC-22 counts bytes, and one
	// byte more than the old file is one byte too many.
	noNewline bool
}

// fsckJournal is the snapshot --fsck works from: every line, in file order, plus the
// count of the ones that did not parse (FR-56 counts them, FR-44 already printed the
// message for each through the reader's own stderr).
type fsckJournal struct {
	lines     []journalLine
	malformed int
}

// records returns the logical state of every id (FR-44): the last usable record with
// that id wins, which is the same map readIndex builds — --fsck must not answer
// questions about a journal with a rule the rest of the program does not use.
func (j *fsckJournal) records() map[string]indexRecord {
	out := map[string]indexRecord{}
	for _, l := range j.lines {
		out[string(l.rec.ID)] = l.rec
	}
	return out
}

// readIndexLines reads the journal the way readIndex does — the same skip rules, the
// same messages on the same lines — and keeps the line text as well, because the
// compaction needs to write lines back. The two readers must not drift apart, and
// keeping one parse here for --fsck while readIndex stays the reader of the other
// modes is the smaller of the two evils: the skip rules are short enough to state in
// one place each and pin with tests on both sides (indexbytes_test.go and
// journaldamage_test.go read them for readIndex; fsck_test.go and fsckcompact_test.go for
// this one).
//
// A journal that cannot be opened returns the error the caller reports: FR-56 rev.29
// makes an unreadable journal a report, and "no discrepancies" would be the one
// answer that mode is not allowed to give without having looked.
func readIndexLines(dirFD int, stderr io.Writer) (*fsckJournal, error) {
	fd, err := openatReadOnly(dirFD, indexName)
	if err != nil {
		if err == syscall.ENOENT {
			// No journal at all: the state of a basket that never held anything.
			return &fsckJournal{}, nil
		}
		return nil, fmt.Errorf("cannot open %s: %w", quoteName(indexName), err)
	}
	defer closeFD(fd)

	jl := &fsckJournal{}
	r := bufio.NewReader(newFDReader(fd))
	line := 0
	for {
		text, tooLong, readErr := readJournalLine(r, maxJournalLine)
		if readErr == io.EOF && text == "" && !tooLong {
			break
		}
		line++
		switch {
		case tooLong:
			// The same damage classes as readIndex, in the same order: a line
			// this long is not a record, and a blank or unparsable line did not
			// parse. Each costs one message (FR-44) and the scan goes on — a
			// reader that stopped at the first bad line would report the rest of
			// the journal as clean, which is how M30 is defined.
			diagf(stderr, "index: skipping malformed line %d", line)
			jl.malformed++
		case strings.TrimSpace(text) == "":
			diagf(stderr, "index: skipping malformed line %d", line)
			jl.malformed++
		default:
			var rec indexRecord
			if err := json.Unmarshal([]byte(text), &rec); err != nil {
				diagf(stderr, "index: skipping malformed line %d", line)
				jl.malformed++
			} else if !usableObjectID(rec.ID) {
				diagf(stderr, "index: skipping malformed line %d", line)
				jl.malformed++
			} else {
				jl.lines = append(jl.lines, journalLine{text: text, rec: rec})
				if readErr == io.EOF {
					// The last line of the file had no newline; the reader has
					// already stripped what it did not have.
					jl.lines[len(jl.lines)-1].noNewline = true
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break // the last line had no newline: it was still a line, and it was read
			}
			return nil, fmt.Errorf("cannot read %s: %w", quoteName(indexName), readErr)
		}
	}
	return jl, nil
}

// compactIndex rewrites the journal under the flock the caller holds (D3-33, D3-34).
// If the last usable record for an ID is restored or purged, drop all its lines:
// deleting just the last one would make an earlier state current again (AC-22).
// For other IDs, malformed and historical restored/purged lines are still dropped;
// a trashed line whose object is absent is rewritten to missing — the verdict --fsck itself
// would print, written where the next reader will find it. Everything else is kept
// byte for byte, the rewrite swaps the state in the line's own bytes, and the other
// rules only remove: the new file can never be larger than the old one (the size half
// of AC-22) and a second run has nothing to do (idempotence).
//
// present is the basket directory as it was read under the same lock: the rewrite
// judges the object's absence by it, and judging by a snapshot taken before the lock
// would let a parallel move turn a live record into "missing" (D3-22's rule).
func compactIndex(dirFD int, jl *fsckJournal, records map[string]indexRecord, present map[string]bool) error {
	kept := make([]journalLine, 0, len(jl.lines))
	changed := false
	for _, l := range jl.lines {
		id := string(l.rec.ID)
		latestState := records[id].State
		switch {
		case latestState == stateRestored || latestState == statePurged:
			changed = true
		case l.rec.State == stateRestored || l.rec.State == statePurged:
			changed = true
		case l.rec.State == stateTrashed && !present[id]:
			// The object is gone and the record still says it could be restored.
			// Writing the verdict the check itself printed is the one judgement
			// the compaction makes; the rest is removal.
			//
			// The swap happens in the line's own bytes and not through a re-encode:
			// "trashed" and "missing" are the same length, so the swapped line is
			// exactly as long as the original and every other byte of it survives
			// untouched. A re-encode could not promise that: encoding/json escapes
			// "&", "<" and ">" and replaces invalid UTF-8 with U+FFFD, and any of
			// those would grow the file (AC-22), trailing newline or its absence
			// included. The token is the one this program's writer emits; a
			// hand-written journal that spells the field differently ("state":
			// "trashed") is not rewritten — the line is kept as it is and --fsck
			// reports it again, which is the honest answer for bytes this program
			// did not write.
			text := strings.Replace(l.text, `"state":"trashed"`, `"state":"missing"`, 1)
			if text == l.text {
				kept = append(kept, l)
				continue
			}
			l.text = text
			kept = append(kept, l)
			changed = true
		default:
			kept = append(kept, l)
		}
	}
	if jl.malformed > 0 {
		// The malformed lines are dropped by the rewrite even when every good line
		// is kept as it is: D3-33 states the drop unconditionally, and a journal of
		// nothing but damage then compacts to an empty file instead of reporting
		// the same damage on every run forever.
		changed = true
	}
	if !changed {
		// Idempotence is cheaper to honour than to re-verify: nothing to drop and
		// nothing to rewrite means no write at all, and the journal keeps its inode,
		// its timestamps and its bytes.
		return nil
	}

	// A leftover of an interrupted compaction is removed deliberately before the
	// create: O_EXCL would otherwise turn the next run into an error it could have
	// avoided, and the name is this program's own (compactTmpName), never a user's.
	// unlinkNameFD is the primitive D3-5 allow-listed for exactly this reuse.
	if err := unlinkNameFD(dirFD, compactTmpName); err != nil && err != syscall.ENOENT {
		return fmt.Errorf("cannot remove the leftover %s: %w", quoteName(compactTmpName), err)
	}

	fd, err := openatTemp(dirFD, compactTmpName)
	if err != nil {
		return fmt.Errorf("cannot create %s: %w", quoteName(compactTmpName), err)
	}
	buf := make([]byte, 0, 4096)
	for i, l := range kept {
		buf = append(buf, l.text...)
		// The line carries its own ending: the newline of the last line is part
		// of the journal, and a journal that ended without one keeps that
		// property (journalLine.noNewline).
		if i < len(kept)-1 || !l.noNewline {
			buf = append(buf, '\n')
		}
	}
	if _, err := writeFD(fd, buf); err != nil {
		closeFD(fd)
		unlinkNameFD(dirFD, compactTmpName)
		return fmt.Errorf("cannot write %s: %w", quoteName(compactTmpName), err)
	}
	// FR-45: the temporary file is on the device before the name that points at it
	// exists. A rename of a file still in the page cache commits a crash to a journal
	// whose records are not there.
	if err := fsyncFD(fd); err != nil {
		closeFD(fd)
		unlinkNameFD(dirFD, compactTmpName)
		return fmt.Errorf("cannot flush %s: %w", quoteName(compactTmpName), err)
	}
	closeFD(fd)

	if err := renameOverwrite(dirFD, compactTmpName, indexName); err != nil {
		// The commit point was not reached: the old journal is intact and the
		// temporary file is taken away, so a failed compaction leaves the basket
		// exactly as the check found it.
		unlinkNameFD(dirFD, compactTmpName)
		return fmt.Errorf("cannot replace %s with %s: %w",
			quoteName(indexName), quoteName(compactTmpName), err)
	}
	if err := fsyncFD(dirFD); err != nil {
		// The swap happened and the directory may not remember it. Saying "the
		// journal is compacted" here would be a success the filesystem cannot back
		// (the D3-4 rule in the other direction), so the message names what is
		// known and what is not — and a repeat run is safe either way.
		return fmt.Errorf("compacted %s but the directory could not be flushed: %v"+
			" (run trash --fsck again)", quoteName(indexName), err)
	}
	return nil
}
