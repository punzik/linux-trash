package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// The metadata journal (FR-40..FR-44). One JSON object per line, appended under
// an exclusive lock, never rewritten: the only operation that rewrites it is
// --fsck --compact (FR-45), which arrives in stage 3, and nothing in the move path
// may truncate it (AC-24). The journal is also the crash log — after a power loss
// the last staged record is the only description of a move that never finished, so
// a line that cannot be parsed must cost a record at most, never the whole file
// (FR-44).
//
// The writer takes the flock for the lifetime of its descriptor and the mode is
// fixed after creation, so the umask cannot leave a group-readable journal of
// another user's files behind (FR-25, FR-43).

// The journal states of FR-41. A logical state is the last record with the same id
// (FR-44); "staged" means the move was journalled but had not completed, which is
// the state a crash leaves behind, not an error.
const (
	stateStaged   = "staged"
	stateTrashed  = "trashed"
	stateRestored = "restored"
	statePurged   = "purged"
	stateMissing  = "missing"
	stateError    = "error"
)

// indexSchemaVersion is the value of the "v" field (FR-41).
const indexSchemaVersion = 1

// indexRecord is one journal line. The field set is FR-41; a reader must ignore
// fields it does not know, which encoding/json does by default, so a later stage
// can add information without making older journals unreadable (FR-40).
type indexRecord struct {
	V     int        `json:"v"`     // schema version, always 1
	ID    byteString `json:"id"`    // name inside the trash directory (arbitrary bytes)
	Src   byteString `json:"src"`   // original absolute path (dir part resolved)
	State string     `json:"state"` // staged|trashed|restored|purged|missing|error
	UTC   string     `json:"utc"`   // RFC 3339, always UTC (FR-31, FR-41)
	UID   int        `json:"uid"`
	GID   int        `json:"gid"`
	Mode  string     `json:"mode"` // octal string, e.g. "0644"
	Type  string     `json:"type"` // file|dir|symlink|fifo|socket|chardev|blockdev
	Size  int64      `json:"size"`
	Dev   uint64     `json:"dev"`
	Ino   uint64     `json:"ino"`
	Nlink uint64     `json:"nlink"`
	Err   string     `json:"err,omitempty"`
}

// byteString is a journal string that survives a round trip with *arbitrary* bytes.
//
// File names are byte strings (NFR-8), and a name from a latin-1 machine is not
// valid UTF-8. encoding/json turns every byte it cannot decode into U+FFFD *while
// writing*: the journal would silently record "caf\ufffd.txt" for a file named
// caf\xe9.txt, and --restore could never rebuild either the name or the source path.
// So the two fields that carry names are written through this type, which escapes
// every byte >= 0x80 as \u00XX. The line stays valid JSON (FR-40) and decodes back
// byte for byte, with one convention stated here because it is the whole point:
// inside this journal an escape in U+0080..U+00FF means one byte, not a code point.
// A file written by some other program in real UTF-8 therefore reads differently —
// this journal is written by this program, and the reader that matters is the one
// after a crash, where guessing wrong loses a file.
type byteString string

// MarshalJSON writes the value as a JSON string with every non-ASCII byte escaped.
func (b byteString) MarshalJSON() ([]byte, error) {
	out := make([]byte, 0, len(b)+8)
	out = append(out, '"')
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == '"':
			out = append(out, '\\', '"')
		case c == '\\':
			out = append(out, '\\', '\\')
		case c == '\n':
			out = append(out, '\\', 'n')
		case c == '\r':
			out = append(out, '\\', 'r')
		case c == '\t':
			out = append(out, '\\', 't')
		case c < 0x20:
			out = append(out, fmt.Sprintf("\\u%04x", c)...)
		case c < 0x80:
			out = append(out, c)
		default:
			// One byte, not one code point: this is the convention above.
			out = append(out, fmt.Sprintf("\\u%04x", c)...)
		}
	}
	return append(out, '"'), nil
}

// UnmarshalJSON reads back what MarshalJSON wrote: the standard decoder turns
// \u00XX into a code point, and every code point below U+0100 is put back into the
// single byte it came from.
func (b *byteString) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	*b = byteString(bytesFromCodePoints(s))
	return nil
}

// bytesFromCodePoints maps each rune in U+0080..U+00FF to one byte and leaves
// everything else as the UTF-8 bytes the decoder produced.
func bytesFromCodePoints(s string) string {
	if isASCII(s) {
		return s
	}
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r >= 0x80 && r <= 0xff {
			out = append(out, byte(r))
			continue
		}
		enc := utf8.AppendRune(make([]byte, 0, 4), r)
		out = append(out, enc...)
	}
	return string(out)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// indexJournal is an open, locked append handle on one user's journal.
type indexJournal struct {
	fd int
	// uid and now are recorded into every line so the writer cannot be asked to
	// stamp a record with an identity it was not opened for.
	uid int
	now func() time.Time
}

// openIndex locks the journal of an already validated per-user directory (its
// descriptor comes from openTrashDirs, which is what made the FR-26/FR-27
// guarantees hold). The lock is taken before the file is opened for appending
// would be a race, so it is taken on this descriptor and held until close:
// flock(2) is per open file description, and close releases it (FR-43).
func openIndex(dirFD, uid int) (*indexJournal, error) {
	// Whether the journal is being created has to be known before it is created:
	// FR-42 promises the staged record survives a crash, and a brand-new file whose
	// directory entry is not on the device yet does not (note N3: the record was
	// fsync'd, the directory was not).
	_, statErr := fstatAt(dirFD, indexName)
	creating := statErr == syscall.ENOENT
	fd, err := lockNamedJournal(dirFD, openatJournal)
	if err != nil {
		return nil, err
	}
	// The mode is asserted rather than trusted: O_CREAT applies the umask, so the
	// file would otherwise inherit whatever the first caller's mask happened to be.
	// The realistic risk is a journal narrower than promised — unreadable by the next
	// run of the same user is impossible, but a umask of 0600 makes a fresh journal
	// mode 0 — and a world-readable one is possible with a mask that clears the group
	// and other bits only after a rename of a file created elsewhere (FR-25, FR-40).
	if chmodErr := fchmodFD(fd, indexFileMode); chmodErr != nil && chmodErr != syscall.EPERM {
		closeFD(fd)
		return nil, fmt.Errorf("cannot set mode %o on %s: %w", indexFileMode, quoteName(indexName), chmodErr)
	}
	if creating {
		// The directory holds the name of the journal; without this the whole file
		// can be missing after a crash even though every record in it was flushed.
		if err := fsyncFD(dirFD); err != nil {
			closeFD(fd)
			return nil, fmt.Errorf("cannot flush the directory of %s: %w", quoteName(indexName), err)
		}
	}
	return &indexJournal{fd: fd, uid: uid, now: trashTime}, nil
}

// openExistingIndex locks a journal for restore without creating it or changing its mode.
func openExistingIndex(dirFD, uid int) (*indexJournal, error) {
	fd, err := lockNamedJournal(dirFD, openatExistingJournal)
	if err != nil {
		return nil, err
	}
	return &indexJournal{fd: fd, uid: uid, now: trashTime}, nil
}

// journalLockTries bounds the re-open loop of lockNamedJournal. The loop exists for
// one race — the compaction of FR-45 renames the journal under the flock — and each
// try is an open and a lock of a file nobody else can be writing by then, so a
// handful of them covers any realistic interleave; exhausting the bound is reported,
// never spun on.
const journalLockTries = 16

// errJournalRenamed says the locked descriptor is not the file the journal name
// points at: the name was swapped under the lock (FR-45's rename) between the open
// and the flock.
var errJournalRenamed = errors.New("the journal name moved under the lock")

// lockNamedJournal opens the journal and takes the flock on it, retrying while the
// descriptor it locked is not the file the name points at.
//
// The retry exists because the lock is on the file, not on the name: open-then-lock
// leaves a window the compaction of FR-45 — the one place this program renames the
// journal — can land in. A mover that opened before the swap and locked after it
// would append its record to the detached old inode: the object survives, but the
// record is lost, which is what FR-43 forbids. Under our own exclusive lock the
// name cannot move again, so comparing the descriptor with the name after the flock
// settles the question: match, and the lock is on the live journal; mismatch, close
// and take it again.
func lockNamedJournal(dirFD int, openJournal func(int, string) (int, error)) (int, error) {
	var moved error
	for tries := journalLockTries; tries > 0; tries-- {
		fd, err := openJournal(dirFD, indexName)
		if err != nil {
			return -1, fmt.Errorf("cannot open %s: %w", quoteName(indexName), err)
		}
		if err := flockExclusive(fd); err != nil {
			closeFD(fd)
			return -1, fmt.Errorf("cannot lock %s: %w", quoteName(indexName), err)
		}
		err = journalIsNamed(dirFD, fd)
		if err == nil {
			return fd, nil
		}
		moved = err
		// Closing releases the lock on the descriptor that was not the name.
		closeFD(fd)
	}
	return -1, fmt.Errorf("cannot lock %s: %w", quoteName(indexName), moved)
}

// journalIsNamed reports whether fd is the file the journal name points at. The
// caller holds the flock and only the compaction renames the journal, so no swap
// can land between the two stats: the answer describes the instant of the lock.
func journalIsNamed(dirFD, fd int) error {
	stFd, err := fstatFD(fd)
	if err != nil {
		return err
	}
	stName, err := fstatAt(dirFD, indexName)
	if err != nil {
		// The name is gone (or was never there): the descriptor cannot be it.
		// Re-opening decides what that means — create, or report.
		return err
	}
	if stFd.Dev != stName.Dev || stFd.Ino != stName.Ino {
		return errJournalRenamed
	}
	return nil
}

// close releases the lock with the descriptor.
func (j *indexJournal) close() {
	if j != nil && j.fd >= 0 {
		closeFD(j.fd)
		j.fd = -1
	}
}

// append writes one record and flushes it to the device. The fsync is not an
// optimisation: FR-42 promises that a crash after the staged record leaves a
// description of the move, and a record still sitting in the page cache is not
// that description.
func (j *indexJournal) append(rec indexRecord) error {
	if rec.V == 0 {
		rec.V = indexSchemaVersion
	}
	if rec.UTC == "" {
		rec.UTC = j.now().Format(time.RFC3339)
	}
	// No default for UID: uid 0 is a value the engine legitimately records (a
	// root-owned file in a user-owned, non-sticky directory is movable by that user),
	// and filling it in here would write a uid/gid pair that no lstat ever produced
	// (FR-41). The journal's own directory name already says whose journal it is.
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("cannot encode the journal record for %s: %w", quoteName(string(rec.ID)), err)
	}
	line = append(line, '\n')
	// Under the same flock, seal a previous unterminated line without changing
	// any of its bytes. Sync the separator with the record before a staged move.
	needsSeparator, err := journalNeedsSeparator(j.fd)
	if err != nil {
		return fmt.Errorf("cannot write trash index: cannot check journal tail: %w", err)
	}
	if needsSeparator {
		line = append([]byte{'\n'}, line...)
	}
	if _, err := writeFD(j.fd, line); err != nil {
		return fmt.Errorf("cannot write trash index: %w", err)
	}
	if err := fsyncFD(j.fd); err != nil {
		return fmt.Errorf("cannot write trash index: %w", err)
	}
	return nil
}

// journalNeedsSeparator inspects just the last byte of the locked journal.
// A short read after a nonempty stat does not prove a record boundary.
func journalNeedsSeparator(fd int) (bool, error) {
	st, err := fstatFD(fd)
	if err != nil {
		return false, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return false, errors.New("journal is not a regular file")
	}
	if st.Size == 0 {
		return false, nil
	}
	var last [1]byte
	n, err := syscall.Pread(fd, last[:], st.Size-1)
	if err != nil {
		return false, err
	}
	if n != len(last) {
		return false, io.ErrUnexpectedEOF
	}
	return last[0] != '\n', nil
}

// journalStaged writes the "staged" half of FR-42 and returns the record, so the
// caller can pass the very same identity to the committed or failed half. Writing
// the two halves from separately built records is how a journal ends up with two
// ids for one move.
func (j *indexJournal) journalStaged(rec indexRecord) (indexRecord, error) {
	rec.State = stateStaged
	if err := j.append(rec); err != nil {
		return indexRecord{}, err
	}
	return rec, nil
}

// journalCommitted writes the state that follows a completed move.
func (j *indexJournal) journalCommitted(rec indexRecord, state string) error {
	rec.State = state
	return j.append(rec)
}

// journalFailed records that the move did not happen, with the OS reason. The
// record is what tells --list that the entry never left the working tree.
func (j *indexJournal) journalFailed(rec indexRecord, reason error) error {
	rec.State = stateError
	rec.Err = reason.Error()
	return j.append(rec)
}

// usableObjectID says whether an id read from the journal can name an object in the
// basket directory. Three things cannot, and all three are refused here rather than at the
// places that use the id, because the list of consumers grows by one every sub-stage and an
// id that reaches a path is already too late to review:
//
//   - the empty id, which would give every such line one identity under "last one wins";
//   - an id containing a separator, refused since 1c for the reason N-g gives;
//   - `.` and `..`, which are not names of anything: inside `<uid>/` they are the directory
//     itself and its parent, so a record holding one describes an object that cannot exist,
//     and `--list` would print the parent directory as a missing object (D3-13). `--restore`
//     takes the id from the same journal and turns it into one component of a rename, so an
//     id like this is the shortest path from a damaged journal to a write outside the basket.
func usableObjectID(id byteString) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsRune(string(id), '/')
}

// readIndex returns the logical state of every id in the journal (FR-44): the last
// record with that id wins, a line that cannot be parsed is skipped with the
// message FR-44 dictates, and the rest of the file is still read.
//
// A short final line without a newline is still parsed: the record was written by
// a process that died between the write and the flush, and it is the one record a
// crash test cares about most.
func readIndex(dirFD int, stderr io.Writer) (map[string]indexRecord, error) {
	fd, err := openatReadOnly(dirFD, indexName)
	if err != nil {
		if err == syscall.ENOENT {
			// No journal at all is the state of a basket that never held anything.
			return map[string]indexRecord{}, nil
		}
		return nil, fmt.Errorf("cannot open %s: %w", quoteName(indexName), err)
	}
	defer closeFD(fd)

	out := map[string]indexRecord{}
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
			// A line this long is damage: the writer emits short records, and a
			// record of 1 MiB is not a record. It is skipped like any other broken
			// line, and scanning continues — that is what FR-44 asks for, and a
			// bufio.Scanner would have given up on the whole file here (M-3).
			diagf(stderr, "index: skipping malformed line %d", line)
		case strings.TrimSpace(text) == "":
			// FR-44 asks for the message on every line that did not parse, and a blank
			// line did not parse. The writer never produces one, so this only ever
			// reports damage — and --fsck counts exactly these messages (FR-56).
			diagf(stderr, "index: skipping malformed line %d", line)
		default:
			var rec indexRecord
			if err := json.Unmarshal([]byte(text), &rec); err != nil {
				diagf(stderr, "index: skipping malformed line %d", line)
			} else if !usableObjectID(rec.ID) {
				// Without an id a record cannot be part of the history of anything, and
				// the "last one wins" rule would give all such lines one identity. An id
				// with a separator is the same class of damage: 1c and 3 turn it into one
				// path component under <uid>/, so it is refused where it is read (N-g).
				diagf(stderr, "index: skipping malformed line %d", line)
			} else {
				out[string(rec.ID)] = rec
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break // the last line had no newline: it was still a line, and it was read
			}
			return nil, fmt.Errorf("cannot read %s: %w", quoteName(indexName), readErr)
		}
	}
	return out, nil
}

// maxJournalLine bounds what one record may occupy. It is not a limit on what the
// reader can survive: a longer line is reported and skipped, the way a malformed
// one is, so the rest of the journal stays readable (FR-44).
const maxJournalLine = 1 << 20

// readJournalLine reads one line without a length cap on the *line*: it returns the
// first max bytes and reports the line as too long, and the next call still starts
// at the next line. A reader that refuses to read past a long line loses every
// record after it, which is the failure FR-44 forbids.
//
// The error reports the end of the file the way both readers need it: io.EOF comes
// *with* the last line when that line had no newline of its own, and alone (with
// empty text) when the file ended on a newline. bufio.ReadLine cannot tell those
// two apart — it answers nil for both and saves the EOF for the next call — and
// the compaction of FR-45 has to know, because a journal that ended without a
// newline must not grow one.
func readJournalLine(r *bufio.Reader, max int) (string, bool, error) {
	part, err := r.ReadString('\n')
	text := strings.TrimSuffix(part, "\n")
	if len(text) > max {
		return text[:max], true, err
	}
	return text, false, err
}

// formatMode renders the "mode" field of FR-41: an octal string with its leading
// zero, which is what a human reads in --list and what a diff against the
// filesystem has to be comparable with.
func formatMode(mode uint32) string {
	// At least four digits: FR-41's example is "0644", and "00" for mode 0 would make
	// --list print values of different widths for the same field (N-h).
	return fmt.Sprintf("0%03o", mode&0o7777)
}

// fdReader is the read side of the same idea: an io.Reader over a descriptor, so
// the journal can be parsed with bufio without os.NewFile taking ownership of the
// descriptor. A finalizer on an os.File would close a descriptor the engine still
// holds, which turns a reader into a use-after-close.
type fdReader struct{ fd int }

func (r fdReader) Read(p []byte) (int, error) {
	n, err := syscall.Read(r.fd, p)
	if n < 0 {
		n = 0
	}
	if n == 0 && err == nil {
		// read(2) on a regular file answers "0 bytes, no error" at the end of the
		// file; io.Reader asks for io.EOF there, and bufio.NewScanner treats a run of
		// (0, nil) as a broken reader rather than as the end of the journal.
		return 0, io.EOF
	}
	return n, err
}

func newFDReader(fd int) io.Reader { return fdReader{fd: fd} }
