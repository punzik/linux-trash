package main

// --list (FR-50, FR-51; AC-19): what the basket of one filesystem holds.
//
// The operation is read-only by construction: it opens the basket with
// openTrashDirsReadOnly, the same entry point --dry-run uses, which checks FR-26 and
// creates nothing, and it reads the journal through readIndex, which skips malformed
// lines the way FR-44 requires. There is no code path here that writes: no O_CREAT, no
// rename, no unlink — and the guard of NFR-4 keeps it that way by failing the build if
// this file ever grows one (docs/allowlist.md).
//
// Two definitions the specification states in one place each and this file has to hold
// together, because the same object can be described by a record, by a file in the
// basket, or by both:
//
//   - a record whose object is not in the basket any more is `missing` (FR-51);
//   - an object in the basket with no record that accounts for it is `orphan` (FR-51).
//
// The second one needs a definition of "accounts for": a record in state `restored` or
// `purged` is a true statement about an object that used to be here, and the object is
// gone by the program's own account. If such an object is nevertheless still in the
// basket, the journal does not describe it, and an object the journal does not describe
// is exactly what FR-51 asks to be reported: the user can still see it, but nothing in
// the index would bring it back.

import (
	"bytes"
	"fmt"
	"io"
	"sort"
	"strings"
	"syscall"
	"time"
)

// listStateValues are the arguments --state accepts: the six states the journal can hold
// (index.go), plus the mark FR-51 computes for an object no record accounts for. They are
// refused strictly, without abbreviations, for the reason X-25 records: an abbreviation
// means one thing today and another after a release adds an option that starts the same
// way.
//
// `missing` is a value here and is not a state of an item: it is the *basket's* verdict
// about a record (the object it describes is not in the directory), while `staged`,
// `trashed` and the rest are what the journal says. A record of an interrupted operation
// whose object is gone is both, and D3-1 says that is a fact to show rather than an error
// to overwrite, so filtering by `staged` finds it and filtering by `missing` finds it too.
var listStateValues = []string{
	stateStaged, stateTrashed, stateRestored, statePurged, stateMissing, stateError,
	markOrphan,
}

// markOrphan is not a journal state and never appears in index.jsonl: it is the name of
// the FR-51 mark for an object no record accounts for, and the value that filters for it.
const markOrphan = "orphan"

// listItem is one line of the listing: one object of the basket, seen from both sides —
// the journal and the directory.
type listItem struct {
	// id is the name inside the basket directory, and the handle --restore and
	// --purge take (FR-52, FR-55), so it is printed first and never wrapped.
	id string
	// src is the recorded source path; empty for an orphan, which has no record.
	src string
	// state is what the journal says about the object: one of the six states of
	// index.go, or `orphan` for an object no record accounts for. It is never
	// overwritten by a mark, because D3-1 asks an interrupted operation to stay visible
	// as `staged` and a failed move to stay visible as `error`.
	state string
	// missing is the first of FR-51's two marks: the record is a live one and its object
	// is not in the basket. It is a separate fact rather than a value of `state` for the
	// reason above, and it is the second sentence of D3-1 — such a record is what
	// `--fsck` is for, and `--list` is where the user first hears about it.
	missing bool
	// utc is the recorded timestamp for a record, and the object's own mtime for an
	// orphan: an orphan has no recorded date, and a listing that prints `-` in a date
	// column cannot be sorted or read by eye. Where the value came from is stated here
	// because nothing in the output says it.
	utc    string
	typ    string
	size   int64
	orphan bool
	// The numeric fields of the record (uid, gid, mode, dev, ino, nlink) travel with the
	// item because D3-8 promises `--json` the fields of indexRecord as they are, not a
	// shortened set: whoever scripts against the listing reads the same names they read
	// from index.jsonl, and a field that is missing here has to be invented later from
	// the basket, where the answer for an object that is no longer there is gone.
	// For an orphan the same fields come from the object itself, and when even the stat
	// failed `details` is false — the output then omits them, which a reader can tell
	// apart from a zero that would be a lie about a device and an inode.
	uid, gid        int
	mode            string
	dev, ino, nlink uint64
	details         bool
	// The reason FR-41 records for a failed move, carried because D3-8 promises the record
	// as it is and `error` is the one state where the listing would otherwise say that
	// something failed and drop the sentence saying what. The human table has no column for
	// it — FR-50 fixes the columns, and a reason is a line of text in a table meant to be
	// scanned — while `--json` is read by whoever has to act on the failure.
	recErr string
}

// listMark is FR-51's mark for an object: `orphan` when no record accounts for it,
// `missing` when a live record does and the object is not in the basket, empty for an
// ordinary object. It is a function rather than a stored field so the mark cannot drift
// away from the two facts it is made of.
func (it listItem) listMark() string {
	switch {
	case it.orphan:
		return markOrphan
	case it.missing:
		return stateMissing
	default:
		return ""
	}
}

// matchesState is what `--state=<value>` selects on, and it is a question with two true
// answers rather than one field: the state the journal wrote, and the verdict about the
// basket. An interrupted operation whose object is gone is a `staged` record *and* a
// `missing` object, and D3-1 says the first word is the one that tells the user what to do
// — so a filter for either of them selects it, and a filter for `trashed` does not.
func (it listItem) matchesState(value string) bool {
	switch value {
	case markOrphan:
		return it.orphan
	case stateMissing:
		return it.missing
	default:
		return it.state == value
	}
}

// destinationFD is the descriptor of the closest basket directory that exists — the
// per-user one, else `.trash`, else the filesystem root (trashdir.go, destination). A
// read-only caller that only wants to ask the filesystem a question about space has no
// use for the path it came with.
func destinationFD(dirs *trashDirs) int {
	fd, _ := dirs.destination()
	return fd
}

// listMode is the --list mode (FR-50). The order of work is the order the failures are
// reported in: an unusable --state argument is answered before the basket is opened, a
// basket that cannot be read is answered before the journal is, and only then does the
// selection run.
func listMode(o *options, _ io.Reader, stdout, stderr io.Writer) int {
	// The value of --state is checked when the option was *given*, not when it is
	// non-empty: `--state=` is a given option with an empty value, and X-25 refuses an
	// empty value rather than letting it mean "no filter" — a filter that silently
	// selects everything is the one answer a user did not ask for.
	if o.value("--state") && !isListState(o.state) {
		return reportError(newArgmatchError("invalid", o.state, "--state",
			[][]string{listStateValues}), stderr)
	}

	// An empty operand is refused for the reason L-5 gives for an empty option value, and
	// it is the same accident: `--list "$FILTER"` with the variable unset arrives as one
	// empty argument, an empty string is a substring of every recorded path, and the
	// selection rule drops the working-directory scope as soon as an operand is given — so
	// the command would answer about the whole basket while the user asked about the
	// directory they are standing in. Nothing is named by an empty operand, so refusing
	// costs the user nothing and guessing on their behalf costs the whole filter.
	for _, op := range o.operands {
		if op == "" {
			return reportError(fmt.Errorf("an empty operand names no object and would list the whole basket"), stderr)
		}
	}

	// The filesystem whose basket is listed: --fs names another path (FR-50), the
	// default is the one the working directory is on. rootOf answers per path, so an
	// unreadable mount table is not fatal here — it falls back to the device rule of
	// FR-20 the same way a move does.
	view := newFSView(stderr)
	target, err := listTargetPath(o)
	if err != nil {
		return reportError(err, stderr)
	}
	sel, err := view.rootOf(target)
	if err != nil {
		return reportError(err, stderr)
	}

	dirs, err := openTrashDirsReadOnly(sel.root)
	if err != nil {
		return reportError(err, stderr)
	}
	defer dirs.close()

	// An absent basket is not an error: there is nothing to list, and the summary line
	// says so with N=0. A basket that exists but is unsafe was refused above.
	items := []listItem{}
	if !dirs.absent {
		items, err = listBasketItems(destinationFD(dirs), stderr)
		if err != nil {
			return reportError(err, stderr)
		}
	}
	items, err = selectListItems(items, o)
	if err != nil {
		return reportError(err, stderr)
	}
	if o.jsonOut {
		return writeListJSON(items, dirs.uidPath, stdout, stderr)
	}
	// `free:` is a fact about the filesystem rather than about the basket, so it is
	// measured whether or not the basket exists: destination() names the closest
	// directory that does (the per-user one, else `.trash`, else the root), and a
	// filesystem with no basket yet still has space. Printing `?` here for a filesystem
	// it could have measured would teach the reader that `?` means "nothing here", which
	// is a different fact and belongs to the entry count.
	free, err := fstatfsFreeBytes(destinationFD(dirs))
	if err != nil {
		// A filesystem that will not answer Fstatfs gets a `?` rather than a zero: a
		// listing that says "0 free" tells the user the basket is full, and that is a
		// lie about a failed measurement.
		free = -1
	}
	writeListTable(items, dirs.uidPath, free, stdout)
	return exitOK
}

// listBasketItems reads the journal and the basket directory and returns one item per
// object, in the order the listing prints them. dirFD is the per-user directory: both
// reads are relative to it, so nothing here walks a path (FR-27).
func listBasketItems(dirFD int, stderr io.Writer) ([]listItem, error) {
	records, err := readIndex(dirFD, stderr)
	if err != nil {
		return nil, err
	}
	names, err := basketNames(dirFD)
	if err != nil {
		return nil, err
	}

	items := make([]listItem, 0, len(records)+len(names))
	// A record in a settled state (`restored`, `purged`) is a true statement about an
	// object that used to be here. If the object is nevertheless still in the directory,
	// the journal does not describe it any more, and an object the journal does not
	// describe is what FR-51 calls an orphan; --fsck in 3d applies the same definition
	// (D3-31). The two loops below share that rule: dropping a settled record's object
	// out of the listing would hide an object the user can see on disk.
	//
	// What the record loop shows besides the live records is what 3d made reachable
	// (D3-37): a `missing` record is the verdict about its own object and the listing
	// is where the user reads it, and a record with a state this program never writes
	// is shown with that state instead of being dropped — the journal names a source
	// for the object, and a listing that hid it would hide the damage too.
	liveRecord := func(id string) bool {
		rec, ok := records[id]
		return ok && (rec.State == stateStaged || rec.State == stateTrashed || rec.State == stateError)
	}
	for id, rec := range records {
		if rec.State == stateRestored || rec.State == statePurged {
			continue
		}
		item := listItem{
			id:      id,
			src:     string(rec.Src),
			state:   rec.State,
			utc:     rec.UTC,
			typ:     rec.Type,
			size:    rec.Size,
			uid:     rec.UID,
			gid:     rec.GID,
			mode:    rec.Mode,
			dev:     rec.Dev,
			ino:     rec.Ino,
			nlink:   rec.Nlink,
			recErr:  rec.Err,
			details: true,
		}
		// An `error` record says the move did not happen (index.go, journalFailed): the
		// object never entered the basket, so its absence from the directory is the
		// content of the record rather than damage, and the missing mark would report
		// the record's own claim as a second, contradicting one.
		if rec.State != stateError {
			item.missing = !names[id]
		}
		items = append(items, item)
	}
	for name := range names {
		if liveRecord(name) {
			continue
		}
		if rec, ok := records[name]; ok && rec.State != stateRestored && rec.State != statePurged {
			// The record loop showed this object with its own state — `missing`, or
			// a state this program does not write — and such a record names the
			// object even when it is not one the listing calls live (D3-37).
			continue
		}
		item := listItem{id: name, state: markOrphan, orphan: true, typ: "?", utc: "-"}
		if st, err := fstatAt(dirFD, name); err == nil {
			item.size = st.Size
			item.typ = objectTypeName(st.Mode)
			// The same rendering the journal writes (move.go, record): an orphan has no
			// recorded stamp, and two date formats in one column would be a trap for
			// whoever sorts or greps this output.
			item.utc = time.Unix(st.Mtim.Sec, st.Mtim.Nsec).UTC().Format(time.RFC3339)
			item.uid, item.gid = int(st.Uid), int(st.Gid)
			item.mode = formatMode(uint32(st.Mode))
			item.dev, item.ino, item.nlink = st.Dev, st.Ino, uint64(st.Nlink)
			item.details = true
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	return items, nil
}

// basketNames lists the basket directory one level deep. index.jsonl is not an object
// and never appears as an orphan, whatever the journal itself says about it: the file
// holds the records, and reporting it as an unaccounted object would make every listing
// of every basket carry one permanent false mark.
func basketNames(dirFD int) (map[string]bool, error) {
	fd, err := openatDir(dirFD, ".", false)
	if err != nil {
		return nil, err
	}
	defer closeFD(fd)

	names := map[string]bool{}
	buf := make([]byte, 4096)
	for {
		n, err := syscall.Getdents(fd, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return names, nil
		}
		for _, name := range direntNames(buf[:n]) {
			if name == "." || name == ".." || name == indexName {
				continue
			}
			names[name] = true
		}
	}
}

// direntNames pulls the names out of one getdents buffer. The layout is the one
// scanDirents documents (dirent64Name and friends); counting entries and naming them
// are separate questions, which is why movewalk.go's emptiness probe does not share
// this function: it must not build strings for a directory it only has to say a word
// about.
func direntNames(buf []byte) []string {
	var out []string
	rest := buf
	for len(rest) > 0 {
		if len(rest) < dirent64Name {
			return out
		}
		recLen := int(uint16(rest[dirent64Reclen]) | uint16(rest[dirent64Reclen+1])<<8)
		if recLen <= dirent64Name {
			// The guard scanDirents states for the same layout (movewalk.go): a record
			// whose length does not reach past the fixed part has no name to read, and
			// slicing `rest[dirent64Name:recLen]` below would panic inside a read-only
			// listing of somebody's basket. The kernel pads records to 8 bytes and does
			// not emit such a record; the reason to check anyway is that this function
			// parses a kernel structure by hand, so the layout is a rule it enforces
			// rather than a shape it assumes. Stopping is the safe answer: what was read
			// so far is real, and inventing a name is not an option.
			return out
		}
		if recLen > len(rest) {
			return out
		}
		name := rest[dirent64Name:recLen]
		if end := bytes.IndexByte(name, 0); end >= 0 {
			name = name[:end]
		}
		if len(name) > 0 {
			out = append(out, string(name))
		}
		rest = rest[recLen:]
	}
	return out
}

// selectListItems applies the selection of FR-50: operands filter by exact id or by
// substring of the source path, no operands at all means "the working directory",
// --all widens that to the whole basket, and --state filters last. The order matters
// only in that --state is a filter on the result rather than a second way to select:
// `--list --state=missing` in a directory lists the missing objects *of that
// directory*, which is what a user typing it means.
//
// One case the specification leaves open, decided here and written where the reader will
// look at it: an orphan has no source directory, so the default scope does not contain
// it. That is not an accident of the data structure — the default scope answers "what did
// I remove from here?", and an object with no record answers nothing about any directory.
// It is reachable by --all and by naming its id, which is how --restore takes it later.
//
// The working directory is read for the scope and its errno is *not* swallowed: an empty
// scope value would match the empty source of every orphan, so a failing getwd would
// quietly widen the listing to exactly the objects the rule above excludes. The failure is
// reported instead; `--all` and an operand remain available and do not need a cwd.
func selectListItems(items []listItem, o *options) ([]listItem, error) {
	out := make([]listItem, 0, len(items))
	cwd := ""
	scoped := len(o.operands) == 0 && !o.all
	if scoped {
		var err error
		if cwd, err = workingDirectory(); err != nil {
			return nil, fmt.Errorf("cannot read the working directory: %w", err)
		}
	}
	for _, it := range items {
		switch {
		case len(o.operands) > 0:
			if !matchesListOperand(it, o.operands) {
				continue
			}
		case scoped:
			if dirPartOf(it.src) != cwd {
				continue
			}
		}
		if o.state != "" && !it.matchesState(o.state) {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

func matchesListOperand(it listItem, operands []string) bool {
	for _, op := range operands {
		if op == it.id || (it.src != "" && strings.Contains(it.src, op)) {
			return true
		}
	}
	return false
}

// dirPartOf is the directory of a recorded source path, in the form the index stores:
// absolute, no trailing slash, "/" for a file at the root.
//
// A path with no slash at all is damage rather than a location — FR-41 writes absolute
// paths — and the answer has to be "no directory I could compare", not a slice: without
// the guard the cut was src[:-1], which panics inside a read-only listing of a basket
// whose journal was edited by hand. The same shape as L-13: the reader of damaged data
// has to survive it, because the point of showing it is to tell the user about it.
func dirPartOf(src string) string {
	if src == "" {
		return ""
	}
	i := lastSlash(src)
	if i < 0 {
		return ""
	}
	if i == 0 {
		return "/"
	}
	return src[:i]
}

func isListState(v string) bool {
	for _, s := range listStateValues {
		if s == v {
			return true
		}
	}
	return false
}
