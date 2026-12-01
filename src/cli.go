package main

import "strings"

// interactiveMode mirrors the rm interactive states (FR-13, FR-14).
type interactiveMode int

const (
	interactiveDefault interactiveMode = iota // ask only for write-protected objects
	interactiveNever                          // -f, --interactive=never
	interactiveOnce                           // -I, --interactive=once
	interactiveAlways                         // -i, --interactive=always
)

// special marks the informational invocations that never reach an operation.
type special int

const (
	specialNone special = iota
	specialHelp
	specialVersion
)

// mode selects the operation of one invocation (FR-1, FR-2d).
type mode int

const (
	modeRemove mode = iota // rm-compatible: move the operands into the trash
	modeList
	modeRestore
	modePurge
	modeFSCK
	modeInit
)

// modeOptions is the canonical order of the mode options. It fixes both the
// wording of the FR-2a diagnostics and the order in which modes are reported.
var modeOptions = []struct {
	mode mode
	id   string
}{
	{modeList, "--list"},
	{modeRestore, "--restore"},
	{modePurge, "--purge"},
	{modeFSCK, "--fsck"},
	{modeInit, "--init"},
}

func (m mode) String() string {
	if m == modeRemove {
		return "remove"
	}
	for _, mo := range modeOptions {
		if mo.mode == m {
			return strings.TrimPrefix(mo.id, "--")
		}
	}
	return "mode?"
}

// options is the parsed command line. Fields hold the effective value of each
// option; "given" records what the user actually typed, keyed by the canonical
// option id, because the combination rules of FR-2a..FR-2c depend on what was
// requested rather than on the resulting default.
type options struct {
	// rm-compatible removal behaviour (FR-3, FR-8, FR-13..FR-15, FR-29, FR-36, FR-38)
	interactive            interactiveMode
	ignoreMissingFiles     bool
	oneFileSystem          bool
	preserveRoot           bool // default true (FR-4)
	preserveRootAll        bool
	recursive              bool
	removeEmptyDirectories bool
	verbose                bool
	allowMountedSubtrees   bool
	failFast               bool
	dryRun                 bool
	presumeInputTTY        bool // FR-58, hidden

	// mode selection and selectors (FR-50..FR-57)
	mode    mode
	all     bool
	fsPath  string
	state   string
	jsonOut bool
	path    string
	to      string
	older   string
	compact bool

	special  special
	operands []string
	given    map[string]bool
}

func newOptions() *options {
	return &options{
		preserveRoot: true,
		given:        map[string]bool{},
	}
}

// mark records that an option was present on the command line.
func (o *options) mark(id string) { o.given[id] = true }

// value reports whether the user explicitly gave the option with this id.
func (o *options) value(id string) bool { return o.given[id] }

// activeModes returns the selected mode options in canonical order.
func (o *options) activeModes() []modeOption {
	var out []modeOption
	for _, mo := range modeOptions {
		if o.given[mo.id] {
			out = append(out, modeOption{mode: mo.mode, id: mo.id})
		}
	}
	return out
}

type modeOption struct {
	mode mode
	id   string
}

// valueKind tells whether an option takes an argument (getopt semantics).
type valueKind int

const (
	noValue valueKind = iota
	optionalValue
	requiredValue
)

// optionSpec documents one command line option. optionTable is the single
// source of truth for the parser (stage 1), the --help text (stage 2, FR-2d
// EXTENSIONS block) and the combination rules below.
//
// id is the canonical display name: the short form when one exists (rm prints
// "-r", not "--recursive"), otherwise the long form. It is also the key used in
// options.given.
type optionSpec struct {
	id     string
	long   string // "" for short-only options, as rm has for -i and -I
	shorts string // accepted short letters, "" for long-only options
	value  valueKind
	ext    bool // extension, not part of rm (FR-2d)
	hidden bool // excluded from --help (FR-58)
	fr     string
}

var optionTable = []optionSpec{
	{"-f", "force", "f", noValue, false, false, "FR-3, FR-8"},
	{"-i", "", "i", noValue, false, false, "FR-13"},
	{"-I", "", "I", noValue, false, false, "FR-14"},
	{"--interactive", "interactive", "", optionalValue, false, false, "FR-3, FR-13"},
	{"-r", "recursive", "rR", noValue, false, false, "FR-9, FR-35"},
	{"-d", "dir", "d", noValue, false, false, "FR-9"},
	{"-v", "verbose", "v", noValue, false, false, "FR-11"},
	{"--one-file-system", "one-file-system", "", noValue, false, false, "FR-15"},
	{"--preserve-root", "preserve-root", "", optionalValue, false, false, "FR-4"},
	{"--no-preserve-root", "no-preserve-root", "", noValue, false, false, "FR-4"},
	{"--help", "help", "", noValue, false, false, "FR-6"},
	{"--version", "version", "", noValue, false, false, "FR-6"},

	{"--list", "list", "", noValue, true, false, "FR-50"},
	{"--restore", "restore", "", optionalValue, true, false, "FR-52, FR-53"},
	{"--purge", "purge", "", noValue, true, false, "FR-55"},
	{"--fsck", "fsck", "", noValue, true, false, "FR-56"},
	{"--init", "init", "", noValue, true, false, "FR-57"},
	{"--all", "all", "", noValue, true, false, "FR-2c, FR-50, FR-52, FR-55"},
	{"--fs", "fs", "", requiredValue, true, false, "FR-50"},
	{"--state", "state", "", requiredValue, true, false, "FR-50"},
	{"--json", "json", "", noValue, true, false, "FR-50"},
	{"--path", "path", "", requiredValue, true, false, "FR-52"},
	{"--to", "to", "", requiredValue, true, false, "FR-53"},
	{"--older-than", "older-than", "", requiredValue, true, false, "FR-55"},
	{"--compact", "compact", "", noValue, true, false, "FR-45, FR-56"},
	{"--dry-run", "dry-run", "", noValue, true, false, "FR-38"},
	{"--allow-mounted-subtrees", "allow-mounted-subtrees", "", noValue, true, false, "FR-29"},
	{"--fail-fast", "fail-fast", "", noValue, true, false, "FR-36"},
	{"---presume-input-tty", "-presume-input-tty", "", noValue, true, true, "FR-58"},
}

// optionByLong finds a spec by its long name, given without the leading "--".
// Short-only options (long == "") are not reachable this way.
func optionByLong(name string) *optionSpec {
	if name == "" {
		return nil
	}
	for i := range optionTable {
		if optionTable[i].long == name {
			return &optionTable[i]
		}
	}
	return nil
}

// optionByShort finds a spec by a single short letter.
func optionByShort(c byte) *optionSpec {
	for i := range optionTable {
		if strings.IndexByte(optionTable[i].shorts, c) >= 0 {
			return &optionTable[i]
		}
	}
	return nil
}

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
	{"--fs", func(m mode) bool { return m == modeList }, "option --fs requires --list"},
	{"--state", func(m mode) bool { return m == modeList }, "option --state requires --list"},
	{"--path", func(m mode) bool { return m == modeRestore }, "option --path requires --restore"},
	{"--to", func(m mode) bool { return m == modeRestore }, "option --to requires --restore"},
	{"--older-than", func(m mode) bool { return m == modePurge }, "option --older-than requires --purge"},
	{"--compact", func(m mode) bool { return m == modeFSCK }, "option --compact requires --fsck"},
}

// checkOptionConflicts enforces the combination rules of FR-2a, FR-2b and
// FR-2c. It is pure logic over the parsed command line, so it is implemented
// and tested here, before the parser that will call it lands in stage 1.
func checkOptionConflicts(o *options) error {
	ms := o.activeModes()
	if len(ms) > 1 {
		// Canonical order keeps the wording deterministic: the later option is
		// reported as the one that "cannot be combined with" the first one.
		return newUsageError("option %s cannot be combined with %s", ms[len(ms)-1].id, ms[0].id)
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
	return nil
}

// specialOption reports the informational options that end option parsing where they
// appear (corpus: f-then-version, help-then-bogus): they print and exit 0, they never
// reach an operation, and so they are neither in the list of options this build acts
// on nor refused by it. parseArgs and the --help note both read this, so the two
// cannot disagree about which options those two are.
func specialOption(id string) bool {
	switch id {
	case "--help", "--version":
		return true
	}
	return false
}

// stage1Options lists the options whose behaviour this build acts on. Everything else
// that parses is recorded and then reported as not implemented: the rule that decides
// it is the same one the removal path follows (FR-30, NFR-4), because an option that is
// accepted but ignored changes what the user believes the run did.
var stage1Options = map[string]bool{
	"-f":                       true,
	"-i":                       true, // FR-13, the questions of 1c3
	"-r":                       true,
	"-d":                       true,
	"-v":                       true,
	"--fail-fast":              true, // FR-36, the loop stops on the first error
	"--one-file-system":        true, // FR-15
	"--allow-mounted-subtrees": true, // FR-29
}

// parseArgs implements the rm-compatible grammar (FR-1, FR-2, FR-3): getopt semantics
// that were verified against rm 9.11.
//
//   - --help and --version take effect where they appear, and getopt permutes
//     operands to the end, so "trash -f --help" and "trash file --help" both
//     print help and exit 0 (corpus: f-then-version, operand-then-version);
//   - an unrecognized option fails immediately, including one that appears
//     after --help (corpus: bogus-then-version, help-then-bogus);
//   - "--" ends option processing, so "-- --help" is a file name (corpus:
//     dashdash-help);
//   - an option that exists but is not implemented yet makes the whole invocation
//     not-implemented rather than being ignored, for the reason given at
//     stage1Options.
//
// Repetition follows FR-3: the last occurrence of an option decides. For the options
// this build acts on that means the same value written twice, so no last-wins logic is
// needed yet; -i and -f, where it matters, arrive with the prompts of 1c3.
func parseArgs(argv []string) (*options, error) {
	o := newOptions()
	unimplemented := false

	for i := 0; i < len(argv); i++ {
		arg := argv[i]

		if arg == "--" {
			// Option processing ends here: the rest are operands.
			o.operands = append(o.operands, argv[i+1:]...)
			break
		}

		switch {
		case strings.HasPrefix(arg, "--") && len(arg) > 2:
			name, _, hasValue := strings.Cut(arg[2:], "=")
			spec := optionByLong(name)
			if spec == nil {
				return nil, newUsageError("unrecognized option '%s'", arg)
			}
			if hasValue && spec.value == noValue {
				// getopt names the option as the user spelled it, without the
				// "=value" part (corpus: force-with-arg).
				return nil, newUsageError("option '--%s' doesn't allow an argument", spec.long)
			}
			if specialOption(spec.id) {
				if spec.id == "--help" {
					o.special = specialHelp
				} else {
					o.special = specialVersion
				}
				return o, nil
			}
			o.mark(spec.id)
			o.apply(spec.id)
			if !stage1Options[spec.id] {
				unimplemented = true
			}

		case len(arg) > 1 && arg[0] == '-':
			for k := 1; k < len(arg); k++ {
				spec := optionByShort(arg[k])
				if spec == nil {
					return nil, newUsageError("invalid option -- '%c'", arg[k])
				}
				o.mark(spec.id)
				o.apply(spec.id)
				if !stage1Options[spec.id] {
					unimplemented = true
				}
			}

		default:
			// An operand: getopt permutes operands to the end, so option
			// scanning continues after it.
			o.operands = append(o.operands, arg)
		}
	}

	if unimplemented {
		return nil, errNotImplemented
	}
	o.mode = modeRemove
	return o, nil
}

// apply records the effect one occurrence of an option has on the parsed options. The
// ids are the canonical ones, so -R and --recursive arrive here as -r.
func (o *options) apply(id string) {
	switch id {
	case "-f":
		// FR-8 and FR-3: -f means "there was nothing there is not an error" and
		// "ask me nothing".
		o.ignoreMissingFiles = true
		o.interactive = interactiveNever
	case "-i":
		// FR-3: -i asks, and it takes back the promise -f made about a missing
		// operand. Both fields move together and the last option written wins, which is
		// what rm does in its own parser and what the corpus pins:
		//
		//	trash -i -f missing  -> silent, exit 0   (-f was last)
		//	trash -f -i missing  -> an error, exit 1 (-i was last)
		o.interactive = interactiveAlways
		o.ignoreMissingFiles = false
	case "-r":
		o.recursive = true
	case "-d":
		o.removeEmptyDirectories = true
	case "-v":
		o.verbose = true
	case "--fail-fast":
		o.failFast = true
	case "--one-file-system":
		o.oneFileSystem = true
	case "--allow-mounted-subtrees":
		o.allowMountedSubtrees = true
	}
}
