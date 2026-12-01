package main

import (
	"fmt"
	"strings"
)

// leadingHyphenHint is rm's diagnose_leading_hyphen (FR-7): after a parse error, an
// argument that looks like an option but is also a file in the working directory is
// almost certainly the file the user meant to name. The line is printed between the
// error and the try-help line:
//
//	rm: unrecognized option '--bogus'
//	Try 'rm ./-foo' to remove the file '-foo'.
//	Try 'rm --help' for more information.
//
// The rule below was read off rm 9.11 on this machine, argument by argument:
//
//   - it runs for every parse error, not only for an unrecognized option: an option
//     that refuses an argument gets the hint too (`rm --recursive=1 -bar`);
//   - the scan is over *all* arguments, in order, and the first existing candidate
//     wins: `rm -zz -bar -qux` with both files present names `-bar`, and a candidate
//     placed before the failing option (`rm -bar -zz`) is still found;
//   - the scan does not stop at `--`: `rm --bogus -- -foo` still hints at `-foo`.
//     Stopping there would be defensible for a parser, but this is a hint about what
//     the user typed, not a re-parse of what the program meant;
//   - a candidate is the argument as typed, tested against `./` + argument: `--opt=1`
//     does not match a file named `--opt`, while a file named `--opt=1` does;
//   - a bare `-` is not a candidate even when a file named `-` exists, because `-`
//     names stdin rather than a mistaken option;
//   - existence is lstat, so a directory and a dangling symlink both count: what is
//     being diagnosed is that something is sitting at that name.
//
// The command half of the line is `./` + the argument as rm would quote it. GNU re-quotes
// the command word, and so do we, because the raw form is not a suggestion but a different
// command: for `-a b` the unquoted `Try 'trash ./-a b'` names two files, ./-a and b, and for
// a name holding a quote the line does not even paste as a shell command. Quoted, the whole
// line is rm's text byte for byte, in every case — so there is nothing to record in §11.
func leadingHyphenHint(argv []string) string {
	for _, arg := range argv {
		if len(arg) < 2 || !strings.HasPrefix(arg, "-") {
			continue
		}
		if _, err := lstatPath("./" + arg); err != nil {
			continue
		}
		return fmt.Sprintf("Try '%s ./%s' to remove the file %s.",
			progName, quoteShellCommand(arg), quoteName(arg))
	}
	return ""
}

// attachLeadingHyphenHint gives a parse error its second line (FR-7). It is called on
// the error path only: a successful parse must not touch the working directory at all,
// so "the program behaves as if the diagnosis did not exist" holds for every invocation
// that did not fail.
func attachLeadingHyphenHint(err error, argv []string) {
	if err == nil {
		return
	}
	ue, ok := err.(*usageError)
	if !ok {
		return
	}
	ue.hint = leadingHyphenHint(argv)
}
