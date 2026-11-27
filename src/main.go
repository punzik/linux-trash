// Command trash is an rm-compatible tool that moves files into a per-filesystem
// trash directory instead of unlinking them.
//
// The specification is docs/requirements.md (Approved). Stage 0 of §15 delivers
// the project skeleton, the rm behaviour corpus harness (scripts/baseline.sh),
// name quoting (FR-10) and the option combination rules (FR-2a..FR-2c). The
// removal engine itself lands in stage 1, so no operand is ever touched by a
// half-implemented path (FR-30, NFR-4).
package main

import (
	"io"
	"os"
)

// modeFunc runs one operation mode and returns the exit code.
type modeFunc func(o *options, stdin io.Reader, stdout, stderr io.Writer) int

// modes maps an operation mode to its implementation. Modes are registered as
// their stages land; an unregistered mode is reported as not implemented
// (FR-1, FR-2).
var modes = map[mode]modeFunc{}

func main() {
	// Signal handling (SIGINT/SIGTERM -> exit 130, FR-37) is wired in stage 1,
	// together with the removal engine it applies to.
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run is the testable body of main.
func run(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o, err := parseArgs(argv)
	if err != nil {
		return reportError(err, stderr)
	}
	switch o.special {
	case specialHelp:
		printUsage(stdout)
		return exitOK
	case specialVersion:
		printVersion(stdout)
		return exitOK
	}
	if err := checkOptionConflicts(o); err != nil {
		return reportError(err, stderr)
	}
	fn, ok := modes[o.mode]
	if !ok {
		diagf(stderr, "%v (mode %s)", errNotImplemented, o.mode)
		return exitFailure
	}
	return fn(o, stdin, stdout, stderr)
}
