package main

import (
	"errors"
	"fmt"
	"io"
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
