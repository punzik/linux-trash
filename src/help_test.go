package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// --help and --version as the user reads them (FR-3, FR-6, FR-2d, AC-23).
//
// These tests check the properties the specification states about the help text, not
// its wording: X-23 records that the text cannot match rm's, so there is no oracle to
// diff against, and a test that pasted the current text would only record it. What can
// go wrong in silence is the *list* — an option that parses but is not documented, the
// hidden test option leaking into the help, the extensions block drifting out of step
// with the parser, a note claiming something is unimplemented after it was built.

func helpOutput(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	printUsage(&b)
	return b.String()
}

// sectionListsOption reports whether one help section documents this option, decided
// by the line's shape rather than by a substring search: the writer puts the usage
// string at the left margin and the description two columns after the longest option,
// or, when the name is too long for the column, the usage alone on its own line. So an
// option is listed when a line starts with the margin, the usage and two spaces, or is
// the margin and the usage. Searching for a bare usage would let "--fs" be
// "documented" by the line of "--fsck".
func sectionListsOption(section, usage string) bool {
	if usage == "" {
		return false
	}
	line := indent(helpIndent) + usage
	for _, l := range strings.Split(section, "\n") {
		if strings.HasPrefix(l, line+"  ") || l == line {
			return true
		}
	}
	return false
}

// TestHelpCoversEveryOption is FR-2d's guarantee written as a test: optionTable is the
// one list of options, so an option that reaches the parser without being documented
// (or documented without being in the parser) is a red test, not a help text that
// quietly stops matching the binary.
func TestHelpCoversEveryOption(t *testing.T) {
	out := helpOutput(t)
	i := strings.Index(out, "\nEXTENSIONS (not part of rm)\n")
	if i < 0 {
		t.Fatalf("--help has no \"EXTENSIONS (not part of rm)\" block (FR-2d):\n%s", out)
	}
	rmPart, extPart := out[:i], out[i:]

	for _, spec := range optionTable {
		h, ok := helpText[spec.id]
		if !ok {
			t.Errorf("option %s has no entry in helpText (document it, or mark it hidden: FR-58)", spec.id)
			continue
		}
		if spec.hidden {
			// A hidden option is documented by *not* being here: an empty usage is
			// the entry that says the option was considered and left out on purpose.
			if h.usage != "" {
				t.Errorf("hidden option %s has usage %q in helpText; FR-58 keeps it out of --help",
					spec.id, h.usage)
			}
			continue
		}
		listed := sectionListsOption(rmPart, h.usage) || sectionListsOption(extPart, h.usage)
		if !listed {
			t.Errorf("option %s is not documented in --help: %q", spec.id, h.usage)
			continue
		}
		// The half of the list is FR-2d: extensions under their own header, and only
		// the rm-compatible ones above it.
		switch {
		case spec.ext && !sectionListsOption(extPart, h.usage):
			t.Errorf("extension %s is not under the EXTENSIONS block (FR-2d)", spec.id)
		case !spec.ext && !sectionListsOption(rmPart, h.usage):
			t.Errorf("rm-compatible option %s is not in the rm part of --help", spec.id)
		}
	}
}

// TestHelpHidesTheTestOption is the AC-23 half that belongs to the help text:
// ---presume-input-tty mirrors rm's own test hook and is not documented.
func TestHelpHidesTheTestOption(t *testing.T) {
	out := helpOutput(t)
	if strings.Contains(out, "presume") {
		t.Errorf("--help documents the hidden option:\n%s", out)
	}
	spec := optionByLong("-presume-input-tty")
	if spec == nil {
		t.Fatal("---presume-input-tty is not in optionTable (FR-58)")
	}
	if !spec.hidden {
		t.Error("---presume-input-tty is not marked hidden in optionTable (FR-58)")
	}
}

// helpColumns is the width the help text is laid out to. The literal belongs in the
// test: help is read in a terminal, and a test that asks the layout code how wide it
// lets itself be cannot notice the layout becoming wider.
const helpColumns = 79

// TestHelpLinesFitTheWidth keeps the layout readable: the column width is computed
// from the longest option, so a line past the limit means the description text grew
// past the layout rather than a style preference. Columns, not bytes: the note contains
// `§`, and a terminal does not know that it weighs two bytes.
func TestHelpLinesFitTheWidth(t *testing.T) {
	for i, line := range strings.Split(helpOutput(t), "\n") {
		if n := utf8.RuneCountInString(line); n > helpColumns {
			t.Errorf("line %d is %d columns wide, the limit is %d:\n%s", i+1, n, helpColumns, line)
		}
	}
	if helpWidth > helpColumns {
		t.Errorf("helpWidth = %d, above the %d columns the help is allowed to use",
			helpWidth, helpColumns)
	}
}

// TestHelpPrintsTheUnimplementedNote is the half that reads the output rather than the
// function: unimplementedNote() can return a correct list that printUsage never prints,
// and a test made only of that function and pendingOptions() would agree with itself
// while --help stays silent about what does not work yet. 3e registered the last option,
// so the note is exercised on a held pending option: the note is infrastructure
// for the stages that parse more than they run.
func TestHelpPrintsTheUnimplementedNote(t *testing.T) {
	holdOptionPending(t, "--init")
	out := helpOutput(t)
	note := unimplementedNote()
	if !strings.Contains(out, helpNoteLead) {
		t.Fatalf("--help does not contain %q", helpNoteLead)
	}
	// Both sides are unwrapped the same way before they are compared: line breaks and
	// the continuation margin are layout, the list inside the note is the claim.
	unwrap := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s,
			"\n"+indent(helpNoteIndent), "\n"), "\n", " ")
	}
	if want := unwrap(helpNoteLead + note[len(helpNoteLead):]); !strings.Contains(unwrap(out), want) {
		t.Errorf("--help does not print the note as unimplementedNote() produced it:\nwant %q", want)
	}
}

// TestHelpSplitsRmOptionsFromExtensions is FR-2d's guarantee written as a test, with
// the names of the extensions fixed here rather than read back from the parser. The
// help text groups options by optionSpec.ext, so a test that asks the table the same
// question it answered cannot notice a mistyped flag: flip ext on --dry-run and --help
// starts claiming that rm has the option, while every derived check still agrees with
// itself. The two lists below are the claim, checked against the table and the output.
func TestHelpSplitsRmOptionsFromExtensions(t *testing.T) {
	rmOptions := []string{"-f", "-i", "-I", "--interactive", "-r", "-d", "-v",
		"--one-file-system", "--preserve-root", "--no-preserve-root", "--help", "--version"}
	extensions := []string{"--list", "--restore", "--purge", "--fsck", "--init", "--all",
		"--all-fs", "--fs", "--state", "--json", "--path", "--to", "--older-than", "--compact",
		"--dry-run", "--allow-mounted-subtrees", "--fail-fast"}

	var inTable, inExt []string
	for _, spec := range optionTable {
		if spec.hidden {
			continue
		}
		inTable = append(inTable, spec.id)
		if spec.ext {
			inExt = append(inExt, spec.id)
		}
	}
	if got, want := strings.Join(inExt, ","), strings.Join(extensions, ","); got != want {
		t.Errorf("options marked as extensions =\n %s,\nwant this list, in this order:\n %s", got, want)
	}
	if got, want := strings.Join(inTable, ","),
		strings.Join(append(append([]string{}, rmOptions...), extensions...), ","); got != want {
		t.Errorf("documented options = %s,\nwant rm's list then extensions %s",
			got, strings.Join(append(append([]string{}, rmOptions...), extensions...), ","))
	}

	out := helpOutput(t)
	i := strings.Index(out, "\nEXTENSIONS (not part of rm)\n")
	if i < 0 {
		t.Fatalf("--help has no EXTENSIONS block (FR-2d):\n%s", out)
	}
	rmPart, extPart := out[:i], out[i:]
	for _, id := range rmOptions {
		if sectionListsOption(extPart, helpText[id].usage) {
			t.Errorf("rm option %s is listed under EXTENSIONS (FR-2d)", id)
		}
	}
	for _, id := range extensions {
		if !sectionListsOption(extPart, helpText[id].usage) {
			t.Errorf("extension %s is not under the EXTENSIONS block (FR-2d)", id)
		}
		if sectionListsOption(rmPart, helpText[id].usage) {
			t.Errorf("extension %s is also listed among the rm options (FR-2d)", id)
		}
	}
}

// TestHelpSaysWhatIsNotBuiltYet is the honest half of FR-2d: the extensions are
// documented before the stages that implement them, so the note has to name exactly
// the options this build refuses — not one that works (that would advertise a broken
// option), and not miss one that refuses (that would advertise a feature that is not
// there). The second loop checks the claim itself through the entry point a user goes
// through, so the note cannot be a list that only agrees with itself.
func TestHelpSaysWhatIsNotBuiltYet(t *testing.T) {
	holdOptionPending(t, "--init")
	note := unimplementedNote()
	if note == "" {
		t.Fatal("the note is empty while options remain unregistered")
	}
	// Un-wrap the note: the continuation margin and the line breaks are layout, and
	// what this test compares is the list inside it.
	body := strings.ReplaceAll(strings.TrimPrefix(note, helpNoteLead),
		"\n"+indent(helpNoteIndent), "\n")
	body = strings.ReplaceAll(body, "\n", " ")
	body = strings.TrimSuffix(body, helpNoteTail)
	var named []string
	for _, f := range strings.Split(body, ", ") {
		named = append(named, strings.TrimSuffix(f, "."))
	}
	got := strings.Join(named, ",")
	want := strings.Join(pendingOptions(), ",")
	if got != want {
		t.Errorf("the note names %q, want the unregistered options %q", got, want)
	}
	for _, spec := range optionTable {
		if (spec.hidden || specialOption(spec.id)) && strings.Contains(note, spec.id) {
			t.Errorf("the note names %s, which --help does not document either", spec.id)
		}
	}
	for _, id := range pendingOptions() {
		code, out, errOut := runOnce(t, id)
		if code != exitFailure || !strings.Contains(errOut, "not implemented") {
			t.Errorf("%s: exit %d, stderr %q; want the not-implemented refusal", id, code, errOut)
		}
		if out != "" {
			t.Errorf("%s: stdout %q, want nothing", id, out)
		}
	}
}

// TestHelpHasNoNoteWhenNothingIsPending is the 3e end of the note's design: the note is
// derived from the parser's own list, and "when the last mode lands the note disappears"
// (version.go) is now a fact about this build, not a promise. --help must not grow an
// empty or stale note, and the pending list it reads must really be empty.
func TestHelpHasNoNoteWhenNothingIsPending(t *testing.T) {
	if names := pendingOptions(); len(names) != 0 {
		t.Fatalf("pendingOptions() = %v, want empty: 3e implemented the last option", names)
	}
	if note := unimplementedNote(); note != "" {
		t.Errorf("unimplementedNote() = %q, want empty", note)
	}
	out := helpOutput(t)
	if strings.Contains(out, helpNoteLead) {
		t.Errorf("--help prints the not-implemented note with nothing pending:\n%s", out)
	}
}

// TestHelpFirstLineIsUsage pins the line a reader and a script look for first.
func TestHelpFirstLineIsUsage(t *testing.T) {
	out := helpOutput(t)
	first, _, _ := strings.Cut(out, "\n")
	if want := "Usage: trash [OPTION]... [FILE]..."; first != want {
		t.Errorf("first line = %q, want %q", first, want)
	}
}

// TestVersionBanner pins the bytes of --version. Everything else in the help output is
// checked as properties (the option list is derived from the parser and would be a
// golden file otherwise); the banner is four fixed lines, one of which states the
// license the program is distributed under, and a claim like that is worth pinning.
func TestVersionBanner(t *testing.T) {
	var b bytes.Buffer
	printVersion(&b)
	// The license lines are written out here rather than assembled from licenseNotice:
	// a test that builds its expectation from the same string the banner prints cannot
	// notice that string being changed. The version number comes from the source, since
	// bumping it is a release action, not a change of wording.
	want := "trash (linux-trash) " + version + "\n" +
		"License GPLv3+: GNU GPL version 3 or later <https://gnu.org/licenses/gpl.html>.\n" +
		"This is free software: you are free to change and redistribute it.\n" +
		"There is NO WARRANTY, to the extent permitted by law.\n"
	if b.String() != want {
		t.Errorf("printVersion =\n%s\nwant:\n%s", b.String(), want)
	}
	if n := strings.Count(b.String(), "\n"); n != 4 {
		t.Errorf("the banner is %d lines, X-23 describes four", n)
	}
	// The banner says GPLv3, so the repository has to say it too. Without this check
	// the two can drift apart in silence and the banner becomes a false statement.
	license, err := os.ReadFile("../LICENSE")
	if err != nil {
		t.Fatalf("the banner names a license the repository does not carry: %v", err)
	}
	if !strings.HasPrefix(string(license), "GNU GENERAL PUBLIC LICENSE") {
		t.Error("LICENSE is not the GNU GPL text the banner names")
	}
	if !strings.Contains(string(license), "Version 3") {
		t.Error("LICENSE is not version 3 of the GNU GPL, which the banner names")
	}
}

// TestVersionIsNotAPlaceholder guards the other half of the banner: a release number
// is a fact about the build, and a build that still prints the placeholder from the
// skeleton claims nothing about itself.
func TestVersionIsNotAPlaceholder(t *testing.T) {
	if version == "" || version == "0.0.0" {
		t.Errorf("version = %q, want a release number", version)
	}
}
