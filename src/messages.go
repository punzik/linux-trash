package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// Exit codes (FR-7, FR-37).
const (
	exitOK      = 0 // everything succeeded
	exitFailure = 1 // at least one error, including argument errors
	exitSignal  = 130
)

// tryHelp follows every usage error (FR-7).
const tryHelp = "Try '" + progName + " --help' for more information."

// errNotImplemented marks behaviour that a later stage implements. Reporting it
// is always preferable to guessing: the failure mode of a half-implemented
// removal path is data loss (FR-30, NFR-4).
var errNotImplemented = errors.New("not implemented at this build stage (see docs/requirements.md §15)")

// usageError is an argument error: the message plus the try-help line (FR-7).
//
// hint is the second line FR-7 asks for when one of the arguments is also a file
// (leadingHyphenHint). It is empty for every error that is not about an option, and
// empty is the common case: a parse error with no file named like an option is the
// ordinary way to fail.
type usageError struct {
	msg  string
	hint string
}

func (e *usageError) Error() string { return e.msg }

func newUsageError(format string, a ...any) error {
	return &usageError{msg: fmt.Sprintf(format, a...)}
}

// argmatchError is a refused *value* of an option, where usageError is a refused option
// *name*. The difference is not cosmetic: the two carry different extra lines, and one of
// them is a line this error must not carry.
//
// A refused value prints the list of accepted values between the message and the try-help
// line. It never carries the leading-hyphen hint, because rm reaches the value check with
// its own argmatch, after getopt has already accepted the name, and the hint is a getopt
// diagnosis. Measured on rm 9.11 with a file named `-foo` in the working directory:
//
//	rm --interactive=bad -foo  -> invalid argument, `Valid arguments are:`, try-help, no hint
//	rm --recursive=1 -foo      -> doesn't allow an argument, the hint, try-help
//
// attachLeadingHyphenHint recognises only *usageError, so the distinction in the code is
// the distinction in the output; the second line of each pair above is what a test pins.
//
// kind is rm's own word for the two failures it distinguishes: "invalid" for a value that
// matches none of the accepted names, "ambiguous" for a value that matches several. A
// strict parser has no ambiguity to report and still prints the word for the empty value,
// because the empty value is not an abbreviation — see setInteractive for why matching the
// wording there costs less than inventing a second difference from the golden record.
type argmatchError struct {
	kind   string
	value  string
	option string
	groups [][]string // accepted values, one line per group; empty prints no list
}

func (e *argmatchError) Error() string {
	return fmt.Sprintf("%s argument %s for %s", e.kind, quoteName(e.value), quoteName(e.option))
}

func newArgmatchError(kind, value, option string, groups [][]string) error {
	return &argmatchError{kind: kind, value: value, option: option, groups: groups}
}

// block is the value list, in the bytes argmatch writes it in: a header, then one line per
// group of names that mean the same thing, each name quoted the way the diagnostics quote
// names. The corpus pins the whole block in golden/interactive-bad-when.
func (e *argmatchError) block() string {
	if len(e.groups) == 0 {
		return ""
	}
	lines := make([]string, 0, len(e.groups)+1)
	lines = append(lines, "Valid arguments are:")
	for _, group := range e.groups {
		names := make([]string, len(group))
		for i, name := range group {
			names[i] = quoteName(name)
		}
		lines = append(lines, "  - "+strings.Join(names, ", "))
	}
	return strings.Join(lines, "\n")
}

// diagf writes one diagnostic line with the "trash: " prefix to stderr (FR-6).
func diagf(w io.Writer, format string, a ...any) {
	fmt.Fprintf(w, "%s: %s\n", progName, fmt.Sprintf(format, a...))
}

// reportError prints err and returns the exit code to use (FR-7): a usage error
// additionally prints the try-help line, and after it the line naming an argument that
// is also a file, when the error carries one. The hint comes first because that is the
// order rm prints it in — the specific suggestion before the general one:
//
//	trash: unrecognized option '--bogus'
//	Try 'trash ./-foo' to remove the file '-foo'.
//	Try 'trash --help' for more information.
func reportError(err error, stderr io.Writer) int {
	diagf(stderr, "%v", err)
	var am *argmatchError
	if errors.As(err, &am) {
		// Between the message and the try-help line, where argmatch prints it.
		if block := am.block(); block != "" {
			fmt.Fprintln(stderr, block)
		}
	}
	var ue *usageError
	if errors.As(err, &ue) && ue.hint != "" {
		fmt.Fprintln(stderr, ue.hint)
	}
	if !errors.Is(err, errNotImplemented) {
		fmt.Fprintln(stderr, tryHelp)
	}
	return exitFailure
}

// errnoReason renders an errno the way the C library does, which is the text the oracle
// prints and the text FR-9 quotes ("Is a directory", "Directory not empty").
//
// Go's errno strings are the C library's strings lower-cased; the corpus pins the
// capitalised form in every case where an errno reaches the user:
//
//	rm: cannot remove 'd': Is a directory
//	rm: cannot remove 'missing': No such file or directory
//	rm: cannot remove 'nn': Directory not empty
//
// so a message whose reason comes from the kernel is capitalised here rather than
// printed as syscall.Errno.Error() spells it. AC-3 compares stderr with the oracle
// byte for byte everywhere §11 does not declare a difference, and capitalisation is not
// one of them.
//
// Only the *reason part* of a message is capitalised. The texts that FR-12 and FR-28
// state verbatim keep the case the spec gives them, so this function is not applied to
// them.
func errnoReason(errno syscall.Errno) string {
	if errno == 0 {
		return ""
	}
	text := errno.Error()
	if text == "" {
		return text
	}
	r, size := utf8.DecodeRuneInString(text)
	if r == utf8.RuneError && size <= 1 {
		// Not a valid UTF-8 start. errno.Error() is ASCII for every errno the
		// syscall package knows, so this cannot be reached by a real errno; upper
		// casing a byte would be a guess, and the text is left as it is.
		return text
	}
	return string(unicode.ToUpper(r)) + text[size:]
}
