package main

// The combination rules of FR-2a, FR-2b and FR-2c live here, apart from the parser that
// feeds them: the parser's job is to read the command line the way getopt does, and this
// file's job is to say which combinations of what it read are legal. The split is also
// what NFR-9 asks for — the two change for different reasons, a new option in one and a
// new interaction in the other, and a reviewer reading either should not have to hold the
// other in mind.
//
// Everything here is pure logic over a parsed command line: no filesystem, no descriptors.
// That is what makes the rules testable without a scratch directory, and it is why the
// diagnostics are produced here rather than at the point a mode would have noticed the
// problem later — FR-2a is a statement about the command line, and it has to be answerable
// before anything is opened.

// removalOnlyOptions are the removal-behaviour options that a mode option
// rejects (FR-2b).
var removalOnlyOptions = []string{
	"-r", "-d", "-i", "-I", "--interactive",
	"--one-file-system", "--allow-mounted-subtrees", "--fail-fast", "--dry-run",
}

// modePairRule states when an option that carries a mode selector is accepted.
type modePairRule struct {
	id     string
	permit func(mode) bool
	hint   string // used when no mode option was given at all (FR-2c)
}

// modePairRules covers the options that only make sense next to a specific mode
// (FR-2b, FR-2c).
var modePairRules = []modePairRule{
	{"-f", func(m mode) bool { return m == modeRemove || m == modeRestore || m == modePurge || m == modeInit }, ""},
	{"-v", func(m mode) bool { return m == modeRemove || m == modeInit }, ""},
	{"--json", func(m mode) bool { return m == modeList }, "option --json requires --list"},
	{"--all", func(m mode) bool { return m == modeList || m == modeRestore || m == modePurge },
		"option --all requires --list, --restore or --purge"},
	{"--all-fs", func(m mode) bool { return m == modeList }, "option --all-fs requires --list"},
	{"--fs", func(m mode) bool { return m == modeList }, "option --fs requires --list"},
	{"--state", func(m mode) bool { return m == modeList }, "option --state requires --list"},
	{"--path", func(m mode) bool { return m == modeRestore }, "option --path requires --restore"},
	{"--to", func(m mode) bool { return m == modeRestore }, "option --to requires --restore"},
	{"--older-than", func(m mode) bool { return m == modePurge }, "option --older-than requires --purge"},
	{"--compact", func(m mode) bool { return m == modeFSCK }, "option --compact requires --fsck"},
}

// modeConflictError is the FR-2a refusal for a line that names more than one mode option.
// It is a function rather than a line inside checkOptionConflicts because the parser has
// to give this same answer before it can run the rest of the combination rules: a line
// with a pending option in it is refused as "not implemented at this build stage", and
// that refusal must not paper over a conflict the user can fix today (see parseArgs).
func modeConflictError(ms []modeOption) error {
	// Canonical order keeps the wording deterministic: the later option is
	// reported as the one that "cannot be combined with" the first one.
	return newUsageError("option %s cannot be combined with %s", ms[len(ms)-1].id, ms[0].id)
}

// checkOptionConflicts enforces the combination rules of FR-2a, FR-2b and
// FR-2c. It is pure logic over the parsed command line, so it is implemented
// and tested here, before the parser that will call it lands in stage 1.
func checkOptionConflicts(o *options) error {
	ms := o.activeModes()
	if len(ms) > 1 {
		return modeConflictError(ms)
	}
	m := modeRemove
	if len(ms) == 1 {
		m = ms[0].mode
	}

	if m != modeRemove {
		for _, id := range removalOnlyOptions {
			if o.value(id) {
				return newUsageError("option %s cannot be combined with %s", ms[0].id, id)
			}
		}
	}

	for _, r := range modePairRules {
		if !o.value(r.id) || r.permit(m) {
			continue
		}
		if m == modeRemove {
			if r.hint == "" {
				// -f and -v are always meaningful for the rm-compatible mode,
				// so no rule can reach this branch with an empty hint.
				return nil
			}
			return newUsageError("%s", r.hint)
		}
		return newUsageError("option %s cannot be combined with %s", r.id, ms[0].id)
	}

	// FR-60: `--all-fs` says every filesystem and `--fs` names one. A line that says both
	// has no answer that is not a guess, so it is refused before anything is opened — the
	// same treatment a pair of mode options gets, and for the same reason: the user has to
	// find out from the exit status, not from which filesystem the output happened to come.
	if o.value("--all-fs") && o.value("--fs") {
		return newUsageError("option --all-fs cannot be combined with --fs")
	}

	// FR-52 (rev.35): an id is the value of --restore and a source path is an operand.
	// Accepting both at once would leave the reader of the line guessing which rule
	// each name was matched by, so the command line is refused before anything is
	// opened — the same answer a wrong combination of options gets (FR-2a).
	if m == modeRestore && len(o.ids) > 0 && len(o.operands) > 0 {
		return newUsageError("option --restore with an id cannot be combined with a path operand")
	}
	return nil
}
