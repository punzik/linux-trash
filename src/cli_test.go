package main

import (
	"errors"
	"strings"
	"testing"
)

// optWith builds an options value in which the given canonical option ids were
// explicitly present on the command line.
func optWith(ids ...string) *options {
	o := newOptions()
	for _, id := range ids {
		o.mark(id)
	}
	return o
}

func TestCheckOptionConflicts(t *testing.T) {
	tests := []struct {
		name    string
		given   []string
		wantErr string // "" means the combination is allowed
	}{
		// Plain rm-compatible invocations never conflict.
		{"bare", nil, ""},
		{"removal flags", []string{"-f", "-r", "-v", "-d", "--one-file-system", "--dry-run", "--fail-fast", "--allow-mounted-subtrees"}, ""},

		// FR-2a: at most one mode option, deterministic wording.
		{"list+restore", []string{"--list", "--restore"}, "option --restore cannot be combined with --list"},
		{"restore+list", []string{"--restore", "--list"}, "option --restore cannot be combined with --list"},
		{"purge+list+init", []string{"--purge", "--list", "--init"}, "option --init cannot be combined with --list"},
		{"fsck+init", []string{"--fsck", "--init"}, "option --init cannot be combined with --fsck"},

		// FR-2b: removal behaviour cannot be mixed with a mode.
		{"list+-r", []string{"--list", "-r"}, "option --list cannot be combined with -r"},
		{"restore+-d", []string{"--restore", "-d"}, "option --restore cannot be combined with -d"},
		{"restore+-r", []string{"--restore", "-r"}, "option --restore cannot be combined with -r"},
		{"purge+-i", []string{"--purge", "-i"}, "option --purge cannot be combined with -i"},
		{"fsck+-I", []string{"--fsck", "-I"}, "option --fsck cannot be combined with -I"},
		{"init+--interactive", []string{"--init", "--interactive"}, "option --init cannot be combined with --interactive"},
		{"list+--dry-run", []string{"--list", "--dry-run"}, "option --list cannot be combined with --dry-run"},
		{"fsck+--fail-fast", []string{"--fsck", "--fail-fast"}, "option --fsck cannot be combined with --fail-fast"},

		// FR-2b: -f and -v are allowed only with the modes that use them.
		{"restore+-f", []string{"--restore", "-f"}, ""},
		{"purge+-f", []string{"--purge", "-f"}, ""},
		{"init+-v", []string{"--init", "-v"}, ""},
		{"init+-f", []string{"--init", "-f"}, ""},
		{"list+-f", []string{"--list", "-f"}, "option -f cannot be combined with --list"},
		{"fsck+-f", []string{"--fsck", "-f"}, "option -f cannot be combined with --fsck"},
		{"list+-v", []string{"--list", "-v"}, "option -v cannot be combined with --list"},

		// FR-2c: selector options need their mode.
		{"json alone", []string{"--json"}, "option --json requires --list"},
		{"all alone", []string{"--all"}, "option --all requires --list, --restore or --purge"},
		{"all-fs alone", []string{"--all-fs"}, "option --all-fs requires --list"},
		{"state alone", []string{"--state"}, "option --state requires --list"},
		{"path alone", []string{"--path"}, "option --path requires --restore"},
		{"to alone", []string{"--to"}, "option --to requires --restore"},
		{"older-than alone", []string{"--older-than"}, "option --older-than requires --purge"},
		{"compact alone", []string{"--compact"}, "option --compact requires --fsck"},

		// Selector options next to the right mode.
		{"list+json+all", []string{"--list", "--json", "--all"}, ""},
		{"restore+all+path+to", []string{"--restore", "--all", "--path", "--to"}, ""},
		{"purge+all+older-than", []string{"--purge", "--all", "--older-than"}, ""},
		{"fsck+compact", []string{"--fsck", "--compact"}, ""},

		// Selector options next to the wrong mode.
		{"list+path", []string{"--list", "--path"}, "option --path cannot be combined with --list"},
		{"list+compact", []string{"--list", "--compact"}, "option --compact cannot be combined with --list"},
		{"init+all", []string{"--init", "--all"}, "option --all cannot be combined with --init"},
		{"purge+json", []string{"--purge", "--json"}, "option --json cannot be combined with --purge"},
		// FR-60: --all-fs belongs to --list alone, and it does not sit next to the
		// option that names one filesystem.
		{"all-fs+list", []string{"--list", "--all-fs"}, ""},
		{"all-fs+all", []string{"--list", "--all", "--all-fs"}, ""},
		{"restore+all-fs", []string{"--restore", "--all-fs"},
			"option --all-fs cannot be combined with --restore"},
		{"purge+all-fs", []string{"--purge", "--all-fs"},
			"option --all-fs cannot be combined with --purge"},
		// The rule looks at presence and not at the value, so --fs is given without one
		// here: the value belongs to the parser, and a line that names both is refused
		// whatever the path in it was.
		{"list+all-fs+fs", []string{"--list", "--all-fs", "--fs"},
			"option --all-fs cannot be combined with --fs"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkOptionConflicts(optWith(tc.given...))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("checkOptionConflicts(%v) = %v, want no error", tc.given, err)
			case tc.wantErr != "" && err == nil:
				t.Errorf("checkOptionConflicts(%v) = nil, want %q", tc.given, tc.wantErr)
			case tc.wantErr != "" && err.Error() != tc.wantErr:
				t.Errorf("checkOptionConflicts(%v) = %q, want %q", tc.given, err.Error(), tc.wantErr)
			}
		})
	}
}

func TestOptionTableIsWellFormed(t *testing.T) {
	byID := map[string]bool{}
	byLong := map[string]bool{}
	for _, s := range optionTable {
		if byID[s.id] {
			t.Errorf("duplicate option id %q", s.id)
		}
		byID[s.id] = true
		if s.id != "" && s.id[0] == '-' && !s.ext && s.long == "" && s.shorts == "" {
			t.Errorf("option %q has neither a long nor a short form", s.id)
		}
		if s.long != "" {
			if byLong[s.long] {
				t.Errorf("duplicate long name %q", s.long)
			}
			byLong[s.long] = true
			if want := "--" + s.long; s.shorts == "" && s.id != want && !isShortPreferred(s.id, want) {
				t.Errorf("option %q: expected id %q for a long-only option", s.id, want)
			}
		}
		if s.fr == "" {
			t.Errorf("option %q must reference its requirement (FR/NFR id)", s.id)
		}
	}
	// -i and -I are short-only in rm, exactly like the corpus expects.
	for _, id := range []string{"-i", "-I"} {
		if optionByLong(id) != nil {
			t.Errorf("%s must not be reachable as a long option", id)
		}
		if optionByShort(id[1]) == nil {
			t.Errorf("%s missing from the table", id)
		}
	}
}

// isShortPreferred accepts the ids that intentionally use the short form even
// though a long name exists (rm prints -r, -f, -v, -d).
func isShortPreferred(id, longID string) bool {
	return id == "-r" || id == "-f" || id == "-v" || id == "-d" || id == "---presume-input-tty"
}

func TestParseArgsStage0(t *testing.T) {
	tests := []struct {
		name    string
		argv    []string
		wantErr string // "" means success
		special special
		notImpl bool
	}{
		{"version", []string{"--version"}, "", specialVersion, false},
		{"help", []string{"--help"}, "", specialHelp, false},
		{"no args", nil, "", specialNone, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o, err := parseArgs(tc.argv)
			if err != nil {
				t.Fatalf("parseArgs(%v) = %v, want success", tc.argv, err)
			}
			if o.special != tc.special {
				t.Errorf("special = %v, want %v", o.special, tc.special)
			}
		})
	}
}

// TestParseArgsInformationalOptionsStopParsing pins the getopt behaviour that
// stage 0 already reproduces: --help and --version act where they appear, so a
// later bad option is never seen while an earlier one still fails. Recorded
// from rm 9.11 in version-then-bogus, bogus-then-version, help-then-bogus and
// bogus-then-help; the stage 1 parser must keep these four behaviours.
func TestParseArgsInformationalOptionsStopParsing(t *testing.T) {
	// getopt permutes operands, so an operand or an earlier valid option does
	// not hide a later --version (corpus: f-then-version, operand-then-version).
	if o, err := parseArgs([]string{"-f", "--version"}); err != nil || o.special != specialVersion {
		t.Errorf(`parseArgs("-f --version") = %v, %v; want version, no error`, o, err)
	}
	if o, err := parseArgs([]string{"file", "--version"}); err != nil || o.special != specialVersion {
		t.Errorf(`parseArgs("file --version") = %v, %v; want version, no error`, o, err)
	}
	if o, err := parseArgs([]string{"--version", "--", "file"}); err != nil || o.special != specialVersion {
		t.Errorf(`parseArgs("--version -- file") = %v, %v; want version, no error`, o, err)
	}
	// After "--" an option-looking word is an operand (corpus: dashdash-version). It
	// is a real operand now that the removal path exists, so what is asserted is that
	// the two names were taken as written and no version was printed.
	parsed, err := parseArgs([]string{"--", "--version", "file"})
	if err != nil {
		t.Fatalf(`parseArgs("-- --version file") = %v, want no error`, err)
	}
	if parsed.special != specialNone {
		t.Errorf(`parseArgs("-- --version file") set special=%v, want none`, parsed.special)
	}
	if len(parsed.operands) != 2 || parsed.operands[0] != "--version" || parsed.operands[1] != "file" {
		t.Errorf(`parseArgs("-- --version file") operands = %v, want [--version file]`, parsed.operands)
	}
	if o, err := parseArgs([]string{"--version", "--bogus"}); err != nil || o.special != specialVersion {
		t.Errorf(`parseArgs("--version --bogus") = %v, %v; want version, no error`, o, err)
	}
	if o, err := parseArgs([]string{"--help", "--bogus"}); err != nil || o.special != specialHelp {
		t.Errorf(`parseArgs("--help --bogus") = %v, %v; want help, no error`, o, err)
	}
	if _, err := parseArgs([]string{"--bogus", "--version"}); err == nil {
		t.Error(`parseArgs("--bogus --version") succeeded, want a usage error`)
	}
}

// holdOptionPending marks an option as not implemented for the duration of one test,
// and puts the map back the way it was at the end. 3e implemented the last option this
// build parses, so the tests of the refusal rule can no longer find a real pending
// option to refuse — but the rule and the machinery around it (the parser's refusal,
// the --help note, the dispatch safety net) stay for the stages that parse more than
// they run, and this is what keeps them honest from the entry point instead of being
// deleted with their last trigger.
//
// The mutation is safe against the -race step only because every test that calls this
// is sequential: a t.Parallel test waits for the whole sequential phase to finish,
// and cleanups run inside it, before any parallel test can read the map.
func holdOptionPending(t *testing.T, id string) {
	t.Helper()
	old, had := implementedOptions[id]
	implementedOptions[id] = false
	t.Cleanup(func() {
		if had {
			implementedOptions[id] = old
		} else {
			delete(implementedOptions, id)
		}
	})
}

func TestParseArgsRefusesUnimplemented(t *testing.T) {
	// An option this build does not act on is refused rather than accepted and
	// ignored: silently ignoring -I would make the run look like the one the user
	// asked for (FR-30, NFR-4). Every group has left this list — -i and -I with
	// --interactive and ---presume-input-tty (1c3, 2c), the two --preserve-root options
	// (2d), --dry-run (2e), the selectors of --list, --restore, --purge and --fsck with
	// --compact (3a…3d) — and 3e implemented --init, the last option this build parses.
	// The rule is tested on a held option: the machinery is infrastructure for
	// the stages that parse more than they run, and it stays tested while nothing real
	// is pending.
	holdOptionPending(t, "--init")
	for _, argv := range [][]string{
		{"--init", "/tmp"},
	} {
		_, err := parseArgs(argv)
		if err == nil {
			t.Errorf("parseArgs(%v) succeeded, want an error", argv)
			continue
		}
		if !errors.Is(err, errNotImplemented) {
			t.Errorf("parseArgs(%v) = %v, want errNotImplemented", argv, err)
		}
	}
}

func TestParseArgsRepeatedForceAndAsk(t *testing.T) {
	// FR-3: the last of -f and -i decides both fields, and it decides both of them.
	// rm does this in its own parser (rm.c:262-272), and the pairs are the ones a user
	// writes when changing their mind on the command line. ignore_missing_files is not
	// a consequence of the interactive mode: -i takes it back, --interactive=never
	// would not, so a rule that reads one field from the other is wrong about one of
	// the two rows.
	for _, tc := range []struct {
		argv        []string
		interactive interactiveMode
		missingOK   bool
	}{
		{[]string{"-i"}, interactiveAlways, false},
		{[]string{"-f"}, interactiveNever, true},
		{[]string{"-f", "-i"}, interactiveAlways, false},
		{[]string{"-i", "-f"}, interactiveNever, true},
		{[]string{"-i", "-f", "-i"}, interactiveAlways, false},
		{[]string{"-f", "-i", "-f"}, interactiveNever, true},
		{[]string{"-if"}, interactiveNever, true},   // grouped: -i then -f
		{[]string{"-fi"}, interactiveAlways, false}, // grouped: -f then -i
	} {
		o, err := parseArgs(tc.argv)
		if err != nil {
			t.Errorf("parseArgs(%v) = %v, want no error", tc.argv, err)
			continue
		}
		if o.interactive != tc.interactive || o.ignoreMissingFiles != tc.missingOK {
			t.Errorf("parseArgs(%v) gave interactive=%v ignore_missing_files=%v, want %v and %v (FR-3)",
				tc.argv, o.interactive, o.ignoreMissingFiles, tc.interactive, tc.missingOK)
		}
	}
}

func TestParseArgsSetsRemovalFlags(t *testing.T) {
	// The flags of substage 1c2 set the fields the engine reads, including the long
	// spellings and the grouped short form (FR-3).
	o, err := parseArgs([]string{"-fv", "--recursive", "--dir", "file"})
	if err != nil {
		t.Fatalf("parseArgs = %v, want no error", err)
	}
	if !o.verbose || !o.recursive || !o.removeEmptyDirectories {
		t.Errorf("flags = verbose %v recursive %v dir %v, want all set",
			o.verbose, o.recursive, o.removeEmptyDirectories)
	}
	if len(o.operands) != 1 || o.operands[0] != "file" {
		t.Errorf("operands = %v, want [file]", o.operands)
	}

	o, err = parseArgs([]string{"-f"})
	if err != nil {
		t.Fatalf("parseArgs(-f) = %v, want no error", err)
	}
	if !o.ignoreMissingFiles || o.interactive != interactiveNever {
		t.Errorf("-f gave ignore_missing_files=%v interactive=%v, want true and never (FR-8, FR-13)",
			o.ignoreMissingFiles, o.interactive)
	}
	if len(o.operands) != 0 {
		t.Errorf("-f operands = %v, want none", o.operands)
	}

	// -R is the same option as -r and reports itself as -r (FR-3, and the FR-2b
	// message prints "-r").
	o, err = parseArgs([]string{"-R", "d"})
	if err != nil || !o.recursive || !o.value("-r") {
		t.Errorf(`parseArgs("-R d") = %v, %v; want recursive set and marked as -r`, o, err)
	}

	// -- ends option processing, and the FR-29/FR-15 flags reach the engine.
	o, err = parseArgs([]string{"--allow-mounted-subtrees", "--one-file-system", "--", "-weird"})
	if err != nil {
		t.Fatalf("parseArgs = %v, want no error", err)
	}
	if !o.allowMountedSubtrees || !o.oneFileSystem {
		t.Errorf("policy flags = %v/%v, want both set (FR-15, FR-29)",
			o.allowMountedSubtrees, o.oneFileSystem)
	}
	if len(o.operands) != 1 || o.operands[0] != "-weird" {
		t.Errorf("operands = %v, want [-weird]", o.operands)
	}
}

func TestParseArgsUsageErrors(t *testing.T) {
	tests := []struct {
		argv    []string
		wantMsg string
	}{
		{[]string{"--bogus"}, "unrecognized option '--bogus'"},
		{[]string{"-n"}, "invalid option -- 'n'"},
		{[]string{"--force=yes"}, "option '--force' doesn't allow an argument"},
		{[]string{"--recursive=no"}, "option '--recursive' doesn't allow an argument"},
	}
	for _, tc := range tests {
		_, err := parseArgs(tc.argv)
		if err == nil {
			t.Fatalf("parseArgs(%v) = nil, want %q", tc.argv, tc.wantMsg)
		}
		if err.Error() != tc.wantMsg {
			t.Errorf("parseArgs(%v) = %q, want %q", tc.argv, err.Error(), tc.wantMsg)
		}
		if _, ok := err.(*usageError); !ok {
			t.Errorf("parseArgs(%v) = %v, want a *usageError", tc.argv, err)
		}
	}
}

func TestPreserveRootOptionsMoveTwoFields(t *testing.T) {
	// FR-4 and D-13. --preserve-root writes one field of rm.c (preserve_root),
	// --preserve-root=all writes the other (x.preserve_all_root), and neither option
	// takes the other field back. The repetitions are measured against rm 9.11, which
	// still refuses by =all after --no-preserve-root (measured on rm 9.11,
	// measurements, case 9), so the pair
	// below is not a guess about what "last one wins" would mean: it is what the last one
	// actually leaves set.
	type fields struct{ root, all bool }
	for _, tc := range []struct {
		argv []string
		want fields
	}{
		{[]string{"-r", "f"}, fields{true, false}},                        // the default
		{[]string{"--preserve-root", "-r", "f"}, fields{true, false}},     // explicit, same effect
		{[]string{"--preserve-root=all", "-r", "f"}, fields{true, true}},  // both
		{[]string{"--no-preserve-root", "-r", "f"}, fields{false, false}}, // D-13: accepted, no effect
		{[]string{"--preserve-root", "--no-preserve-root", "-r", "f"}, fields{false, false}},
		{[]string{"--no-preserve-root", "--preserve-root", "-r", "f"}, fields{true, false}},
		{[]string{"--preserve-root=all", "--no-preserve-root", "-r", "f"}, fields{false, true}},
		{[]string{"--no-preserve-root", "--preserve-root=all", "-r", "f"}, fields{true, true}},
		{[]string{"--preserve-root=all", "--preserve-root", "-r", "f"}, fields{true, true}},
	} {
		o, err := parseArgs(tc.argv)
		if err != nil {
			t.Errorf("parseArgs(%v) = %v, want it to parse", tc.argv, err)
			continue
		}
		if o.preserveRoot != tc.want.root || o.preserveRootAll != tc.want.all {
			t.Errorf("parseArgs(%v) = preserveRoot %v, preserveRootAll %v; want %v, %v",
				tc.argv, o.preserveRoot, o.preserveRootAll, tc.want.root, tc.want.all)
		}
	}
}

func TestPreserveRootBadArgumentIsABareRefusal(t *testing.T) {
	// The value is refused with one line and no try-help (FR-4); the type is what decides
	// that, reportError reading it. The message quotes the value the way the corpus quotes
	// it (preserve-root-bad-arg), and the quoting is quoteName rather than %q because the
	// bytes of a name are quoted one way in this program (FR-10).
	_, err := parseArgs([]string{"--preserve-root=nope", "f"})
	var be *bareError
	if !errors.As(err, &be) {
		t.Fatalf("parseArgs error = %v (%T), want a *bareError", err, err)
	}
	if want := "unrecognized --preserve-root argument: 'nope'"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if standsAlone(err) != true {
		t.Error("the refusal must not carry the try-help line")
	}
}

func TestNoPreserveRootTakesNoArgument(t *testing.T) {
	// The option has no value in rm's own option table either, so this is the ordinary
	// getopt refusal rather than the value refusal above: the two differ by the try-help
	// line, which this one keeps.
	_, err := parseArgs([]string{"--no-preserve-root=x", "f"})
	if want := "option '--no-preserve-root' doesn't allow an argument"; err == nil || err.Error() != want {
		t.Errorf("parseArgs error = %v, want %q", err, want)
	}
	if _, ok := err.(*usageError); !ok {
		t.Errorf("parseArgs error = %v (%T), want a *usageError", err, err)
	}
}

func TestNotImplementedStandsAlone(t *testing.T) {
	// standsAlone decides the try-help line for two kinds of error, and the second one is
	// older than 2d: the build-stage report must not grow a line telling the user to read
	// a --help that does not describe the missing behaviour yet (mutation m21 of the 2d
	// review dropped this half of the rule and the suite stayed green). 3e registered the
	// last option, so the refused option is held pending for the test: what the
	// check needs is any option this build refuses, not a particular one.
	holdOptionPending(t, "--init")
	code, _, errOut := runRemovedStrings([]string{"--init", "/tmp"}, "")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if strings.Contains(errOut, "Try 'trash --help'") {
		t.Errorf("stderr = %q, want no try-help line", errOut)
	}
	if !strings.Contains(errOut, "not implemented at this build stage") {
		t.Errorf("stderr = %q, want the build-stage report", errOut)
	}
}
