package main

import (
	"fmt"
	"io"
	"strings"
)

// Program identity (FR-1).
const (
	progName  = "trash"
	version   = "0.2.1"
	programID = "linux-trash"
)

// licenseNotice is the second half of --version: the license under which this
// repository is distributed (the LICENSE file in its root) and the warranty notice
// that goes with it. Both are the standard GNU form, so a reader who has seen the
// banner of any other free program reads ours without a translation step.
const licenseNotice = "License GPLv3+: GNU GPL version 3 or later <https://gnu.org/licenses/gpl.html>.\n" +
	"This is free software: you are free to change and redistribute it.\n" +
	"There is NO WARRANTY, to the extent permitted by law.\n"

// printVersion implements --version (FR-6: stdout, exit 0).
//
// The first line is the identity FR-6 names, in the `prog (id) version` form scripts
// grep for; X-23 records that this whole text is trash's own and cannot be rm's.
// The "Written by" line GNU prints after the license is deliberately absent: the
// repository names no author, and a banner that invents one is worse than a banner
// with one line fewer. TestVersionBanner pins these bytes.
func printVersion(w io.Writer) {
	fmt.Fprintf(w, "%s (%s) %s\n", progName, programID, version)
	fmt.Fprint(w, licenseNotice)
}

// helpEntry is one option's help text: how it is written in the left column and the
// description that follows it. A description containing "\n" is continued under the
// second column, so the wording here carries no padding.
type helpEntry struct {
	usage string
	desc  string
}

// helpText is the wording of --help, keyed by the canonical option id that optionTable
// and options.given use.
//
// The *set* of documented options does not come from this map but from optionTable
// (see printOptionHelp): an option added to the parser shows up in --help without a
// second edit, and a hidden one (FR-58) cannot leak. TestHelpCoversEveryOption is the
// other half — it fails when an option has no entry here.
//
// The descriptions are written to fit helpWidth in the description column, one line
// each; the longest option name and the longest line are both checked by tests rather
// than counted by hand.
var helpText = map[string]helpEntry{
	"-f": {"-f, --force", "ignore nonexistent files and arguments,\nnever prompt"},
	"-i": {"-i", "prompt before every removal"},
	"-I": {"-I", "prompt once before removing more than three\nfiles, or when removing recursively"},
	"--interactive": {"--interactive[=WHEN]",
		"prompt according to WHEN: never, once (-I),\nor always (-i); without WHEN, always"},
	"-r": {"-r, -R, --recursive", "move a directory with all its contents"},
	"-d": {"-d, --dir", "move empty directories"},
	"-v": {"-v, --verbose", "explain what is being done"},
	"--one-file-system": {"--one-file-system",
		"refuse an operand on a different device\nthan its parent directory"},
	"--preserve-root": {"--preserve-root[=all]",
		"refuse '/' (the default); with 'all', also\nrefuse an operand on its own device"},
	"--no-preserve-root": {"--no-preserve-root", "accepted for rm compatibility; '/' is never moved"},
	"--help":             {"--help", "display this help and exit"},
	"--version":          {"--version", "output version information and exit"},

	"--list":       {"--list", "list the trash entries of this directory"},
	"--restore":    {"--restore[=ID]", "move entries back; an operand is a source path"},
	"--purge":      {"--purge", "delete entries; the only option that deletes"},
	"--fsck":       {"--fsck", "check the trash directories and their index"},
	"--init":       {"--init", "create a filesystem's trash directory (root)"},
	"--all":        {"--all", "every entry of this filesystem's trash"},
	"--all-fs":     {"--all-fs", "the trash of every mounted filesystem"},
	"--fs":         {"--fs=PATH", "only the filesystem PATH belongs to"},
	"--state":      {"--state=STATE", "only entries in this state"},
	"--json":       {"--json", "JSONL on stdout, no human-readable text"},
	"--path":       {"--path=SRC", "entries from this path or from inside it"},
	"--to":         {"--to=DIR", "restore into DIR, not where it came from"},
	"--older-than": {"--older-than=DURATION", "entries older than DURATION"},
	"--compact":    {"--compact", "rewrite the index (with --fsck)"},
	"--dry-run":    {"--dry-run", "report what would move, change nothing"},
	"--allow-mounted-subtrees": {"--allow-mounted-subtrees",
		"move a subtree with mounted directories inside"},
	"--fail-fast": {"--fail-fast", "stop at the first error, skip the rest"},
	// The entry of FR-58: an empty usage is the statement that this option was
	// considered for --help and left out on purpose, which is what the test checks
	// instead of trusting a missing key.
	"---presume-input-tty": {"", ""},
}

// Layout of the option list: two spaces of indent, the option, and the description
// from a fixed column — the layout GNU's own help uses, which is also what keeps a
// long option name from pushing the description of every short one to the right.
const (
	helpIndent = 2
	helpColumn = 29
	helpWidth  = 79
	helpGapMin = 2 // the least separation between the two columns
	// helpNoteIndent is the margin the wrapped lines of the note keep.
	helpNoteIndent = 2
)

// printUsage prints the whole --help text (FR-3, FR-6: stdout, exit 0).
func printUsage(w io.Writer) {
	fmt.Fprintf(w, "Usage: %s [OPTION]... [FILE]...\n", progName)
	fmt.Fprintf(w, "Move the FILE(s) to %s in the root of their filesystem,\n", trashDirName)
	fmt.Fprintf(w, "instead of unlinking them.\n")

	fmt.Fprint(w, "\n")
	printOptionHelp(w, false)
	// The header FR-2d names literally.
	fmt.Fprint(w, "\nEXTENSIONS (not part of rm)\n")
	printOptionHelp(w, true)

	if note := unimplementedNote(); note != "" {
		fmt.Fprint(w, "\n"+note+"\n")
	}
	fmt.Fprint(w, helpNotes)
}

// printOptionHelp writes one half of the option list: the rm-compatible options or the
// extensions (FR-2d), in the order of optionTable, skipping the hidden ones (FR-58).
func printOptionHelp(w io.Writer, extensions bool) {
	for _, spec := range optionTable {
		if !sectionOf(spec, extensions) {
			continue
		}
		h := helpText[spec.id]
		lines := strings.Split(h.desc, "\n")
		left := indent(helpIndent) + h.usage
		col := helpColumn
		if len(left)+helpGapMin > col {
			// An option longer than the column keeps the description on the next
			// line rather than pushing the layout wider than a terminal.
			fmt.Fprintln(w, left)
		} else {
			fmt.Fprint(w, left+indent(col-len(left)))
		}
		fmt.Fprintln(w, lines[0])
		for _, line := range lines[1:] {
			fmt.Fprintln(w, indent(col)+line)
		}
	}
}

// sectionOf decides which half of --help an option belongs to. Hidden options
// (FR-58) are in neither.
func sectionOf(spec optionSpec, extensions bool) bool {
	if spec.hidden {
		return false
	}
	return spec.ext == extensions
}

func indent(n int) string { return strings.Repeat(" ", n) }

// pendingOptions are the documented options this build parses but does not act on, in
// the order of optionTable. It is the same fact the parser decides on (implementedOptions),
// read the other way round, which is what keeps the note in --help from claiming
// something is unimplemented a substage already built.
func pendingOptions() []string {
	var out []string
	for _, spec := range optionTable {
		if spec.hidden || specialOption(spec.id) || implementedOptions[spec.id] {
			continue
		}
		out = append(out, spec.id)
	}
	return out
}

// unimplementedNote names the options of --help that this build does not run yet.
//
// --help has to document the extensions (FR-2d), and until the stages that implement
// them land, most of them answer `not implemented at this build stage`. Help that
// described --purge without saying so would advertise a feature that is not there, so
// the note says which lines of the list are promise and not yet behaviour. It is
// derived from the parser's own list rather than written out: each option a substage
// registers drops out of the note, and when the last mode lands the note disappears.
func unimplementedNote() string {
	names := pendingOptions()
	if len(names) == 0 {
		return ""
	}
	// The continuation lines line up under the first name, the way the option list
	// lines up under its column: the note is a paragraph the reader scans, not a
	// wall of text. The first line is shorter because it carries the lead.
	body := wrapFirst(strings.Join(names, ", ")+helpNoteTail,
		helpWidth-len(helpNoteLead), helpWidth-helpNoteIndent)
	return helpNoteLead + strings.ReplaceAll(body, "\n", "\n"+indent(helpNoteIndent))
}

// The two halves of the note, separated from the list they wrap so that a test can
// read the list back out of the text instead of matching substrings.
const (
	helpNoteLead = "Not implemented in this build: "
	helpNoteTail = ". These options parse and then refuse with an explicit error " +
		"(dev/requirements.md \u00a715) rather than doing something else."
)

// wrapFirst lays text out at a fixed width, where the first line has a different
// width from the rest (the note starts with a lead that the continuation lines do
// not carry). A word longer than the width is left alone rather than split: half an
// option name is worse than a line a few columns past the limit.
func wrapFirst(s string, firstWidth, width int) string {
	var out []string
	line := ""
	for _, word := range strings.Split(s, " ") {
		limit := width
		if len(out) == 0 {
			limit = firstWidth
		}
		switch {
		case line == "":
			line = word
		case len(line)+1+len(word) <= limit:
			line += " " + word
		default:
			out = append(out, line)
			line = word
		}
	}
	if line != "" {
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// helpNotes is the prose after the option list: what the program promises (the basket,
// and the one option that deletes anything), the notices an rm user looks for, and
// where the deviations from rm are written down.
const helpNotes = `
Each filesystem keeps its own trash:
  <fs-root>/` + trashDirName + `/<uid>/<YYMMDDHHMMSS>-<name>
  <fs-root>/` + trashDirName + `/<uid>/index.jsonl  (the original path of each entry)
Nothing is deleted except by --purge and --fsck --compact.

By default trash does not move directories. Use --recursive (-r or -R) to
move a directory with its contents, or --dir (-d) for an empty one.

Any attempt to move a file whose last file name component is '.' or '..' is
rejected with a diagnostic.

To move a file whose name starts with a '-', for example '-foo', use one of
these commands:
  trash -- -foo

  trash ./-foo

The differences from rm are listed in README.md. An operand that cannot be
moved stays where it is, and the exit code says so.
`
