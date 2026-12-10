package main

// The three printers of the listing: the human table with the summary line of D-19, the
// JSONL stream, and the two of them over the baskets of several filesystems (FR-60). They
// are apart from the reading of a basket because they are the part a user sees and a script
// parses — the place where a change is a change of *output*, which is the kind of change
// that has to be made in one file and read in one go, while the code that decides which
// objects belong in the listing is a different question and changes for different reasons.
//
// All of them are given the same []listItem the reading half produced, so the views cannot
// disagree about what was found; what they decide separately is only how to say it.

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// writeListTable prints the human listing (FR-50): a header, one line per object, and
// the summary of D-19. Columns are separated by two spaces and the last column is free
// text, because source paths are arbitrary bytes (NFR-8): a fixed-width table would
// have to decide what to do with a name containing two spaces, and the answer would be
// wrong for either the reader or the script.
//
// FR-51 asks `--list` to mark `missing` and `orphan`, and FR-50 names five columns, so
// the mark is printed as a bracketed field at the end of the line rather than by quietly
// changing what one of those columns means. The state of an ordinary object is not
// printed at all: a `trashed` tag on every line would say nothing, and a reader who wants
// the state of every object has --json, where `state` is a field of its own.
//
// What the table cannot do is survive a name with a newline in it: the bytes of a source
// path are printed as they are (NFR-8), so such a name continues onto the next line and the
// entry count stops matching the number of lines. `ls -l` and `rm -v` make the same trade,
// and the answer for a machine is the same one it always was — --json escapes and prints
// exactly one line per object. Quoting in the table would keep the rows and change the
// bytes, and the bytes are what NFR-8 is about.
func writeListTable(items []listItem, trashPath string, free int64, stdout io.Writer) {
	writeListHeader(stdout)
	total := writeListRows(items, stdout)
	writeListSummary(items, total, trashPath, free, stdout)
}

// writeListHeader prints the one column header of the table. It is apart from the rows
// because FR-60 prints one header for a listing of several filesystems: the header names
// the columns, and the columns are the same wherever the objects came from.
func writeListHeader(stdout io.Writer) {
	fmt.Fprintln(stdout, "ID  DATE(UTC)  TYPE  SIZE  SOURCE")
}

// writeListRows prints one line per object and returns the total size of the ones it
// printed. The size comes back rather than being kept by the caller because the summary
// line of D-19 and the total of FR-60 count the same thing, and two counts of one number
// are two numbers that can disagree.
func writeListRows(items []listItem, stdout io.Writer) int64 {
	var total int64
	for _, it := range items {
		src := it.src
		if it.orphan {
			// The object has no source to name; the basket name is already in the ID
			// column, and inventing a path would make the line look restorable.
			src = "-"
		}
		mark := it.listMark()
		if mark != "" {
			mark = "  [" + mark + "]"
		}
		fmt.Fprintf(stdout, "%s  %s  %s  %d  %s%s\n", it.id, it.utc, it.typ, it.size, src, mark)
		total += it.size
	}
	return total
}

// writeListSummary is the line of D-19: what the listing found, where the basket is, and
// how much space the filesystem has.
func writeListSummary(items []listItem, total int64, trashPath string, free int64, stdout io.Writer) {
	freeText := "?"
	if free >= 0 {
		freeText = strconv.FormatInt(free, 10)
	}
	fmt.Fprintf(stdout, "%d entries, %d bytes, trash: %s, free: %s\n",
		len(items), total, trashPath, freeText)
}

// writeListAllTable prints the human listing of several filesystems (FR-60): one header,
// then the rows of each basket under the line of D-19 that says which basket they came
// from, and one total at the end.
//
// A filesystem with no basket contributes nothing, and a listing with nothing to print
// prints nothing. Both are FR-60's rules rather than omissions: a basket that does not
// exist says nothing about the objects on that filesystem, and a header followed by no
// rows and a summary naming a basket nobody listed would be the one output here that
// reads as a fact and is not. The caller answers the empty case the way `--list` answers
// an empty basket today.
//
// The total is printed only when more than one filesystem contributed. With one it would
// repeat the line above it in different words, and the line above it already carries the
// basket's path and the space the filesystem has.
func writeListAllTable(baskets []fsBasket, stdout io.Writer) {
	printed := []fsBasket{}
	for _, b := range baskets {
		if !b.absent {
			printed = append(printed, b)
		}
	}
	if len(printed) == 0 {
		return
	}

	writeListHeader(stdout)
	var entries int
	var size int64
	for _, b := range printed {
		total := writeListRows(b.items, stdout)
		writeListSummary(b.items, total, b.uidPath, b.free, stdout)
		entries += len(b.items)
		size += total
	}
	if len(printed) > 1 {
		fmt.Fprintf(stdout, "%d entries, %d bytes, %d baskets\n", entries, size, len(printed))
	}
}

// writeListAllJSON prints the machine-readable listing of several filesystems (FR-60).
// The format is the one `--json` has always had, once per basket: a JSONL stream is a
// stream of objects, and each object already names the basket it came from in `trash`, so
// a reader that groups by that field groups correctly and a reader that does not care
// about filesystems reads the same stream it read before.
func writeListAllJSON(baskets []fsBasket, stdout, stderr io.Writer) int {
	for _, b := range baskets {
		if code := writeListJSON(b.items, b.uidPath, stdout, stderr); code != exitOK {
			return code
		}
	}
	return exitOK
}

// writeListJSON prints the machine-readable listing (FR-50): one JSON object per line and
// no human text in stdout, which is why the summary line of D-19 has no place here. Field
// names are the journal's own so that a script reading the listing reads the same
// names it reads from index.jsonl; `missing` and `orphan` are the two facts only the
// listing can know.
//
// All three paths of the line — `id`, `src`, `trash` — are printed as `byteString`, the
// journal's own type, and that is not decoration: a plain Go string through encoding/json
// replaces every byte of a name that is not valid UTF-8 with U+FFFD (NFR-8 is exactly about
// such names), and the `id` of the listing is the argument --restore takes — a listing that
// mangles it prints an id that cannot be restored from. The basket path is not an argument
// today, but it is in the same line as a `src` that is, and a reader that decoded one field
// of the line and got a directory that does not exist would have no way to know which of the
// two lied. Leaving one path plain was the defect the first two were fixed for.
// byteString escapes byte by byte, so the line stays valid JSON and decodes back to the same
// bytes it had on disk. The convention inside those escapes (one escape, one byte) is written
// where a reader of this output will meet it: README, section on --list, because a
// general-purpose JSON decoder does not know it and gets different bytes.
func writeListJSON(items []listItem, trashPath string, stdout io.Writer, stderr io.Writer) int {
	enc := json.NewEncoder(stdout)
	for _, it := range items {
		rec := map[string]any{
			"v":     indexSchemaVersion,
			"id":    byteString(it.id),
			"src":   byteString(it.src),
			"state": it.state,
			"utc":   it.utc,
			"type":  it.typ,
			"size":  it.size,
			"trash": byteString(trashPath),
		}
		if it.orphan {
			rec["orphan"] = true
		}
		// The six fields `--json` promises from the record. They are printed together and
		// under the names the journal uses, so `--json` and `index.jsonl` can be read by
		// the same code — which is also why `mode` stays the octal *string* of FR-41
		// rather than becoming a number here: two spellings of one value in two files is
		// a rule nobody can remember. Absent only when nothing knows the answer (an
		// orphan whose stat failed), because a zero device and a zero inode would be
		// reported as facts.
		if it.details {
			rec["uid"] = it.uid
			rec["gid"] = it.gid
			rec["mode"] = it.mode
			rec["dev"] = it.dev
			rec["ino"] = it.ino
			rec["nlink"] = it.nlink
		}
		// The two marks are fields of their own, and `state` keeps the word the journal
		// wrote. A reader that had to compare one string could not tell "a record says
		// the object is here and the directory disagrees" from "the record itself says it
		// is not here" — and for an interrupted operation those are different problems.
		if it.recErr != "" {
			rec["err"] = it.recErr
		}
		if it.missing {
			rec["missing"] = true
		}
		if err := enc.Encode(rec); err != nil {
			diagf(stderr, "cannot write the listing: %v", err)
			return exitFailure
		}
	}
	return exitOK
}
