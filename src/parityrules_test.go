package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The named rules AC-3 allows between the recorded answer of rm and the answer
// this build gives. A rule is not a licence to ignore a difference: it says which
// difference §11 has recorded, and it is only ever consulted where the bytes
// already disagree, so a rule that never fires on a real difference is dead code
// and TestAC3ParityCorpus says so.
//
// Order matters and is the order of the table: the whole-stream rules first
// (they are the two that may change the number of lines), then the line rules
// that replace a line outright, then the anchored rewrites that fix the text of a
// line. A difference none of them claims fails the case.

// parityRule is one comparison rule of AC-3. Exactly one of the three hooks is
// set: stream compares a whole stream, line compares one line, rewrite turns a
// recorded line into the line this build must print.
type parityRule struct {
	id      string // "R-name", the name AC-3 and §11 use
	dev     string // "X-24", the row of §11 the rule stands for
	stream  func(pc *parityCase, want, got []byte) (bool, string)
	line    func(pc *parityCase, want, got string) (bool, string)
	rewrite func(line string) (string, bool)
}

// The two names a recorded line can carry: the program that produced the corpus
// and this one. They are here rather than inline so that the anchored rules below
// say which of the two they look for.
//
// parityProgName and parityTryHelp are the harness's OWN copy of what the program
// has to print (FR-24, FR-7). The rules must not build an expectation out of the
// production constants: an expectation taken from the code under test cannot fail
// when that code changes, which is the one thing AC-3 may not allow. TestHarness-
// CopiesMatchTheProgram pins the copies against the constants, so a rename or a
// rewording is loud twice — in the corpus and in that test — and the fix has to be
// a decision about the specification, not an edit here.
const (
	oracleProg     = "rm"
	parityProgName = "trash"
	parityTryHelp  = "Try 'trash --help' for more information."
	diagPrefix     = parityProgName + ": "
	extensionsH    = "EXTENSIONS (not part of rm)"
)

// parityRules is the whole set. The order is the order they are consulted in.
var parityRules = []parityRule{
	{id: "R-help", dev: "X-23", stream: ruleHelp},
	{id: "R-X25", dev: "X-25", stream: ruleX25},
	{id: "R-verbose", dev: "X-2", line: ruleVerbose},
	{id: "R-X10", dev: "X-10", line: ruleDots},
	{id: "R-name", dev: "X-24", rewrite: rewriteName},
	{id: "R-move", dev: "X-1", rewrite: rewriteMove},
}

// compare answers the AC-3 question for one case: does this build's answer match
// the recorded one, allowing only the rules above? It returns the rules it had to
// apply and, when the case fails, one description of what was not explained.
func (pc *parityCase) compare() (rules []string, problem string) {
	if pc.exit != pc.Exit {
		problem = fmt.Sprintf("exit = %d, rm recorded %d (stderr %q)", pc.exit, pc.Exit, pc.stderr)
		return nil, problem
	}
	for _, s := range []struct {
		name      string
		want, got []byte
	}{
		{"stdout", pc.baselineCase.stdout, pc.stdout},
		{"stderr", pc.baselineCase.stderr, pc.stderr},
	} {
		used, why := pc.compareStream(s.name, s.want, s.got)
		rules = append(rules, used...)
		if why != "" {
			if problem != "" {
				problem += "; " + why
			} else {
				problem = why
			}
		}
	}
	return rules, problem
}

// compareStream compares one stream. The channel is not a rule: what rm wrote to
// stdout has to be what this build writes to stdout, so the two streams are
// compared apart and never against each other.
func (pc *parityCase) compareStream(name string, want, got []byte) ([]string, string) {
	if string(want) == string(got) {
		return nil, ""
	}
	for _, r := range parityRules {
		if r.stream == nil {
			continue
		}
		claimed, why := r.stream(pc, want, got)
		if !claimed {
			continue
		}
		if why != "" {
			return nil, fmt.Sprintf("%s: %s", r.id, why)
		}
		return []string{r.id}, ""
	}

	wantLines, gotLines := splitParityLines(want), splitParityLines(got)
	if len(wantLines) != len(gotLines) {
		return nil, fmt.Sprintf("%s: %d line(s) recorded, %d printed; only R-help and R-X25 may change the number of lines and neither applies here (recorded %q, printed %q)",
			name, len(wantLines), len(gotLines), want, got)
	}
	var used []string
	for i := range wantLines {
		if wantLines[i] == gotLines[i] {
			continue
		}
		rule, why := pc.explainLine(name, wantLines[i], gotLines[i])
		if why != "" {
			return used, fmt.Sprintf("%s line %d: %s", name, i+1, why)
		}
		used = append(used, rule...)
	}
	return used, ""
}

// explainLine accounts for one pair of disagreeing lines. It returns the rules
// that did the work — a line of the corpus can need two of them — or the reason
// nothing explains it.
func (pc *parityCase) explainLine(stream, want, got string) (rule []string, problem string) {
	for _, r := range parityRules {
		if r.line == nil {
			continue
		}
		claimed, why := r.line(pc, want, got)
		if !claimed {
			continue
		}
		if why != "" {
			return nil, fmt.Sprintf("%s does not cover it: %s", r.id, why)
		}
		return []string{r.id}, ""
	}

	// The anchored rewrites, applied until the text stops changing: R-move reads
	// the line R-name has already renamed, and one pass each is enough for the two.
	kept := want
	var applied []string
	for pass := 0; pass < len(parityRules); pass++ {
		changed := false
		for _, r := range parityRules {
			if r.rewrite == nil {
				continue
			}
			if next, ok := r.rewrite(kept); ok && next != kept {
				kept = next
				changed = true
				if !contains(applied, r.id) {
					applied = append(applied, r.id)
				}
			}
		}
		if !changed {
			break
		}
	}
	if kept == got {
		if len(applied) == 0 {
			// The bytes disagreed and no rewrite took anything away, yet the text
			// came out equal: impossible, and saying so is cheaper than being wrong.
			return nil, "the lines differ and no rule can account for it"
		}
		return applied, ""
	}
	return nil, fmt.Sprintf("no rule accounts for it (recorded %q, printed %q, after %v: %q)", want, got, applied, kept)
}

// splitParityLines cuts a stream into lines with their terminators kept, so that
// a prompt ("rm: remove regular empty file 'f'? ", no newline) stays a distinct
// shape from a line and cannot be matched by a rule that expects one.
func splitParityLines(b []byte) []string {
	var out []string
	for len(b) > 0 {
		i := strings.IndexByte(string(b), '\n')
		if i < 0 {
			out = append(out, string(b))
			break
		}
		out = append(out, string(b[:i+1]))
		b = b[i+1:]
	}
	return out
}

func contains(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}

// ruleHelp is X-23: the text of --help and --version cannot match rm, because it
// describes this program. What is still checked is the exit code (compared
// before any rule runs), the channel, and that the output is a real usage message
// with the extensions block, or a real version banner naming the license.
func ruleHelp(pc *parityCase, want, got []byte) (bool, string) {
	switch {
	case strings.HasPrefix(string(want), "Usage: rm "):
		if !strings.HasPrefix(string(got), "Usage: "+parityProgName+" ") {
			return true, fmt.Sprintf("--help printed %q, want a usage line for this program", firstLine(got))
		}
		if !strings.Contains(string(got), extensionsH) {
			return true, fmt.Sprintf("--help output has no %q block", extensionsH)
		}
		return true, ""
	case strings.HasPrefix(string(want), "rm (GNU coreutils)"):
		if !strings.HasPrefix(string(got), parityProgName+" (linux-trash) ") {
			return true, fmt.Sprintf("--version printed %q, want this program's banner", firstLine(got))
		}
		if !strings.Contains(string(got), "GPL") {
			return true, "--version output does not name the license (X-23)"
		}
		return true, ""
	}
	return false, ""
}

// ruleX25 is X-25: rm has one special line for an abbreviation of
// --no-preserve-root and no try-help; this build answers the general parse error,
// which is one line longer. The abbreviation itself is taken from the case's own
// argv, so the rule checks our message rather than repeating it.
func ruleX25(pc *parityCase, want, got []byte) (bool, string) {
	const recorded = "rm: you may not abbreviate the --no-preserve-root option\n"
	if string(want) != recorded {
		return false, ""
	}
	abbrev := ""
	for _, a := range pc.args {
		if strings.HasPrefix(a, "--no-p") && optionByLong(strings.TrimPrefix(a, "--")) == nil {
			abbrev = a
			break
		}
	}
	if abbrev == "" {
		return true, "the case records an abbreviation of --no-preserve-root but its argv has none"
	}
	want2 := "trash: unrecognized option " + quoteName(abbrev) + "\n" + parityTryHelp + "\n"
	if string(got) != want2 {
		return true, fmt.Sprintf("printed %q, want %q", got, want2)
	}
	return true, ""
}

var recordedRemoved = regexp.MustCompile(`^removed (?:directory )?('.*'|"(?:[^"\\]|\\.)*"|\$\$.*)$`)

// ruleVerbose is X-2: -v prints `trashed '<arg>' -> '<path>'` instead of rm's
// `removed '<arg>'`. The rule keeps the part that is comparable — the operand in
// its quoting, byte for byte — and checks the part that cannot be predicted (the
// name the basket gave the object) by looking at this case's basket.
func ruleVerbose(pc *parityCase, want, got string) (bool, string) {
	m := recordedRemoved.FindStringSubmatch(strings.TrimRight(want, "\n"))
	if m == nil || !strings.HasSuffix(want, "\n") {
		return false, ""
	}
	quoted := m[1]
	prefix := "trashed " + quoted + " -> "
	if !strings.HasPrefix(got, prefix) {
		return true, fmt.Sprintf("printed %q, want the same operand in the same quoting after %q", got, prefix)
	}
	// The line terminator is part of the line: -v prints one line per operand, and a
	// build that drops the \n differs from rm in a way no §11 row allows. Without this
	// check the rule would compare the destination after trimming it away.
	if !strings.HasSuffix(got, "\n") {
		return true, fmt.Sprintf("printed %q without the line terminator", got)
	}
	tail := strings.TrimSuffix(strings.TrimPrefix(got, prefix), "\n")
	entries, err := pc.basketEntries()
	if err != nil {
		return true, fmt.Sprintf("cannot read this case's basket: %v", err)
	}
	if !contains(entries, tail) {
		return true, fmt.Sprintf("the destination %q is not a file in this case's basket %s", tail, pc.uidPath)
	}
	return true, ""
}

// basketEntries is the case's basket as the program would print it: every entry
// of <scratch>/.trash/<uid> in the quoting of FR-10, so that the destination of a
// -v line is checked by existing there and not by matching a pattern.
func (pc *parityCase) basketEntries() ([]string, error) {
	names, err := os.ReadDir(pc.uidPath)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	for _, e := range names {
		out = append(out, quoteName(filepath.Join(pc.uidPath, e.Name())))
	}
	return out, nil
}

// ruleDots is X-10: an operand whose last component is "." or ".." is refused
// before the kernel is asked, so where rm reports the EISDIR it got, this build
// names the refusal. The operand comes from the case's argv, so the rule cannot
// drift into "any refusal of any kind".
func ruleDots(pc *parityCase, want, got string) (bool, string) {
	const prefix, suffix = "rm: cannot remove ", ": Is a directory\n"
	if !strings.HasPrefix(want, prefix) || !strings.HasSuffix(want, suffix) {
		return false, ""
	}
	quoted := strings.TrimSuffix(strings.TrimPrefix(want, prefix), suffix)
	for _, arg := range pc.args {
		if quoteName(arg) != quoted {
			continue
		}
		if name := lastComponent(arg); name != "." && name != ".." {
			// The operand is an ordinary directory, so this is rm's EISDIR and the
			// refusal of FR-5 does not apply: the difference is X-1, not X-10.
			return false, ""
		}
		want2 := diagPrefix + "refusing to remove '.' or '..' directory: skipping " + quoteName(arg) + "\n"
		if got != want2 {
			return true, fmt.Sprintf("printed %q, want %q", got, want2)
		}
		return true, ""
	}
	return false, ""
}

// rewriteName is X-24 and A-2: the name of the program inside the text of a
// message. Anchored on purpose — the corpus has operands that contain `rm:`, and
// a free substring replacement would rewrite the user's file name.
func rewriteName(line string) (string, bool) {
	switch {
	case strings.HasPrefix(line, oracleProg+": "):
		return parityProgName + ": " + strings.TrimPrefix(line, oracleProg+": "), true
	case strings.HasPrefix(line, "Try '"+oracleProg+" "):
		return "Try '" + parityProgName + " " + strings.TrimPrefix(line, "Try '"+oracleProg+" "), true
	}
	return line, false
}

// rewriteMove is X-1: the operation is a move into the basket, not an unlink. It
// runs after rewriteName, so it only ever sees this program's own prefix, and it
// touches the message skeleton, never the quoted operand inside it.
func rewriteMove(line string) (string, bool) {
	const from, to = parityProgName + ": cannot remove ", parityProgName + ": cannot move "
	if !strings.HasPrefix(line, from) {
		return line, false
	}
	return to + strings.TrimPrefix(line, from), true
}

// firstLine is the first line of a stream, for a failure message.
func firstLine(b []byte) string {
	s := string(b)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// TestAC3RulesHaveSpecRows pins the other half of AC-3: a rule without a row in
// §11 is as much a failure as a difference without a rule. The rows are read from
// the specification rather than from a list here, so deleting a row from §11
// reddens the rule that was standing for it.
// TestHarnessCopiesMatchTheProgram pins the harness's own strings against the ones
// the program prints. Without it the rules could read their expectation out of the
// code under test and stay green when that code is rewritten; with it a change to
// the program name or the try-help text reddens the corpus AND this test, which
// names the two files so the next reader sees the decision that has to be made.
func TestHarnessCopiesMatchTheProgram(t *testing.T) {
	if parityProgName != progName {
		t.Fatalf("parity harness expects the program name %q, src/version.go says %q: "+
			"the name is FR-24, so change it in the specification first", parityProgName, progName)
	}
	if parityTryHelp != tryHelp {
		t.Fatalf("parity harness expects the try-help line %q, src/messages.go says %q: "+
			"the line is FR-7, so change it in the specification first", parityTryHelp, tryHelp)
	}
}

func TestAC3RulesHaveSpecRows(t *testing.T) {
	doc, err := os.ReadFile("../docs/requirements.md")
	if err != nil {
		t.Fatalf("read the specification: %v", err)
	}
	for _, r := range parityRules {
		if r.dev == "" {
			t.Errorf("rule %s names no row of §11", r.id)
			continue
		}
		if !strings.Contains(string(doc), "| "+r.dev+" |") {
			t.Errorf("rule %s stands for %s, which is not a row of §11", r.id, r.dev)
		}
	}
}

// The negative half of every rule: each one must fire on the difference it claims
// and must refuse a pair that differs somewhere else. A rule that accepts
// whatever it is given is worse than no rule, because it turns AC-3 into a check
// of exit codes.
func TestAC3RulesRefuseWhatTheyDoNotCover(t *testing.T) {
	pc := &parityCase{
		baselineCase: &baselineCase{Case: "unit", args: []string{"dir/.."}},
		uidPath:      t.TempDir(),
	}
	if err := os.WriteFile(filepath.Join(pc.uidPath, "261201120000-f"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := quoteName(filepath.Join(pc.uidPath, "261201120000-f"))

	for _, tc := range []struct {
		name, want, got string
		rule            string // "" when no rule may claim the pair
	}{
		{"verbose ok", "removed 'f'\n", "trashed 'f' -> " + entry + "\n", "R-verbose"},
		{"verbose, other name", "removed 'f'\n", "trashed 'g' -> " + entry + "\n", ""},
		{"verbose, name outside the basket", "removed 'f'\n", "trashed 'f' -> '/nowhere/f'\n", ""},
		// The recorded line ends with \n, so a printed line without it differs from rm
		// by more than X-2: one operand must not become two lines' worth of output.
		{"verbose, no line terminator", "removed 'f'\n", "trashed 'f' -> " + entry, ""},
		{"dots", "rm: cannot remove 'dir/..': Is a directory\n",
			"trash: refusing to remove '.' or '..' directory: skipping 'dir/..'\n", "R-X10"},
		{"dots, not a dot operand", "rm: cannot remove 'dir/x': Is a directory\n",
			"trash: refusing to remove '.' or '..' directory: skipping 'dir/x'\n", ""},
		{"dots, prompt refused elsewhere", "rm: cannot remove 'dir/..': Is a directory\n",
			"trash: cannot move 'dir/..': Is a directory\n", ""},
		{"a name that contains the program name", "rm: cannot remove 'rm: not a prefix': No such file or directory\n",
			"trash: cannot move 'rm: not a prefix': No such file or directory\n", "R-name+R-move"},
		{"a name that only looks like the try-help", "rm: cannot remove 'Try 'rm --help' inside'\n",
			"trash: cannot move 'Try 'rm --help' inside'\n", "R-name+R-move"},
		{"a word rm never prints", "rm: cannot remove 'f': Is a directory\n", "trash: cannot delete 'f': Is a directory\n", ""},
		{"a reason that changed", "rm: cannot remove 'f': Permission denied\n", "trash: cannot move 'f': Access denied\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotRule, why := pc.explainLine("stderr", tc.want, tc.got)
			if tc.rule == "" {
				if why == "" {
					t.Errorf("a rule explained it as %q; these lines differ outside any row of §11", gotRule)
				}
				return
			}
			if why != "" {
				t.Fatalf("%s should have explained it: %s", tc.rule, why)
			}
			if strings.Join(gotRule, "+") != tc.rule {
				t.Errorf("explained by %s, want %s", strings.Join(gotRule, "+"), tc.rule)
			}
		})
	}
}

// specRowPairs are the rows of §11 the corpus does not exercise: it has no case of
// an unreadable directory under -d (X-12), of a refusal inside a -r tree (X-14),
// of a trailing slash after a non-directory (X-19), of the order of the checks and
// the questions (X-20), of a question written to /dev/full (X-21) or of a
// non-printable byte in the FR-7 hint (X-22) — the measurement behind the table in
// docs/stage2.md §2.2.
//
// None of them has a rule, and each pair below is shaped like the difference its
// row records. Every one of them has to come out unexplained. If one day a rule
// explains one, the rule set has grown wide enough to swallow a difference nobody
// described, which is the failure AC-3 was written to prevent.

// TestAC3RulesNoFreeSubstring is the same demand aimed at one rule: the rewrite of
// X-24 must not reach inside a quoted operand, whatever the operand says.
func TestAC3RulesNoFreeSubstring(t *testing.T) {
	for _, line := range []string{
		"rm: cannot remove 'a rm: b': No such file or directory\n",
		"rm: cannot remove 'x Try 'rm --help' y': No such file or directory\n",
	} {
		got, ok := rewriteName(line)
		if !ok {
			t.Fatalf("rewriteName did not rewrite %q", line)
		}
		if strings.Count(got, "rm:") != strings.Count(line, "rm:")-1 {
			t.Errorf("rewriteName replaced inside the operand: %q", got)
		}
	}
	if got, ok := rewriteMove("trash: cannot move 'cannot remove': Is a directory\n"); ok {
		t.Errorf("rewriteMove rewrote a line that was already ours: %q", got)
	}
}
