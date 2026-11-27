package main

import (
	"errors"
	"fmt"
	"io"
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
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func newUsageError(format string, a ...any) error {
	return &usageError{msg: fmt.Sprintf(format, a...)}
}

// diagf writes one diagnostic line with the "trash: " prefix to stderr (FR-6).
func diagf(w io.Writer, format string, a ...any) {
	fmt.Fprintf(w, "%s: %s\n", progName, fmt.Sprintf(format, a...))
}

// reportError prints err and returns the exit code to use (FR-7): a usage error
// additionally prints the try-help line.
func reportError(err error, stderr io.Writer) int {
	diagf(stderr, "%v", err)
	if !errors.Is(err, errNotImplemented) {
		fmt.Fprintln(stderr, tryHelp)
	}
	return exitFailure
}
