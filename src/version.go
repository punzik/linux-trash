package main

import (
	"fmt"
	"io"
)

// Program identity (FR-1).
const (
	progName  = "trash"
	version   = "0.0.0"
	programID = "linux-trash"
)

// printVersion implements --version (FR-6: stdout, exit 0).
// The GNU banner layout is reproduced so that scripts grepping for
// "<prog> (" keep working; the license/author block arrives with stage 2
// together with the full --help text (FR-3).
func printVersion(w io.Writer) {
	fmt.Fprintf(w, "%s (%s) %s\n", progName, programID, version)
}

// printUsage prints the usage line. The complete help text, including the
// "EXTENSIONS (not part of rm)" block (FR-2d), is stage 2 work (FR-3).
func printUsage(w io.Writer) {
	fmt.Fprintf(w, "Usage: %s [OPTION]... [FILE]...\n", progName)
	fmt.Fprintf(w, "Move the FILE(s) to %s instead of unlinking them.\n", trashDirName)
}
