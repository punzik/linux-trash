package main

// FR-59: the repository ships completion scripts for bash, zsh and fish. The parser's
// option table is the single source of truth for what the program accepts, so these
// tests do not trust a copied option list: they ask each script what it offers and
// compare that with the table and with the combination rules of FR-2b. A new option
// that nobody completed is a red test, and so is a completion that offers an option
// the selected mode rejects.
//
// The scripts are shell code, not program code. Bash and fish are driven the way their
// users drive them (a fake COMP_WORDS array; `complete -C`); zsh has no equally cheap
// way to run `_arguments` outside a completion widget, so its script is parsed and its
// option names are compared with the table.

import (
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	completionBash = "../completions/trash.bash"
	completionZsh  = "../completions/_trash"
	completionFish = "../completions/trash.fish"
)

func readCompletionScript(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the completion script %s: %v", path, err)
	}
	return string(data)
}

// modeOptionID is the option that selects m, in the spelling the parser uses.
func modeOptionID(m mode) string {
	for _, mo := range modeOptions {
		if mo.mode == m {
			return mo.id
		}
	}
	return ""
}

func isModeOptionID(id string) bool {
	for _, mo := range modeOptions {
		if mo.id == id {
			return true
		}
	}
	return false
}

// modePermits is the FR-2b half that optionTable does not carry: an option named in
// modePairRules is accepted only in the modes its rule permits. The rules themselves
// are the parser's; this test reads them rather than restating them.
func modePermits(spec optionSpec, m mode) bool {
	for _, r := range modePairRules {
		if r.id == spec.id {
			return r.permit(m)
		}
	}
	return true
}

func containsID(ids []string, id string) bool {
	for _, s := range ids {
		if s == id {
			return true
		}
	}
	return false
}

// completionLongSpellings is what the scripts must offer in mode m: every documented
// long option the parser accepts there. The mode selectors are offered while no mode
// is chosen (removal is the default), and the selected one stays offered afterwards.
func completionLongSpellings(m mode) map[string]bool {
	want := map[string]bool{}
	active := modeOptionID(m)
	for _, spec := range optionTable {
		if spec.hidden {
			continue
		}
		if m != modeRemove && containsID(removalOnlyOptions, spec.id) {
			continue
		}
		if !modePermits(spec, m) {
			continue
		}
		if isModeOptionID(spec.id) && m != modeRemove && spec.id != active {
			continue
		}
		if spec.long != "" {
			want["--"+spec.long] = true
		}
	}
	return want
}

// completionShortSpellings is the short half; it is only checked in the removal mode,
// where every short option of the table is legal, so the table can answer alone.
func completionShortSpellings() map[string]bool {
	want := map[string]bool{}
	for _, spec := range optionTable {
		if spec.hidden {
			continue
		}
		for i := 0; i < len(spec.shorts); i++ {
			want["-"+string(spec.shorts[i])] = true
		}
	}
	return want
}

func completionSet(lines []string) map[string]bool {
	out := map[string]bool{}
	for _, line := range lines {
		if line != "" {
			out[line] = true
		}
	}
	return out
}

func splitCompletionOutput(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// bashCandidates runs _trash with the given command line and returns COMPREPLY. The
// current word is the last element of words, the way COMP_CWORD points at it.
func bashCandidates(t *testing.T, words ...string) []string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not available to drive the completion script")
	}
	const harness = `
source "$1" || exit 1
shift
COMP_WORDS=("$@")
COMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))
_trash
for word in "${COMPREPLY[@]}"; do
	printf '%s\n' "$word"
done
`
	args := append([]string{"-c", harness, "bash", completionBash}, words...)
	out, err := exec.Command(bash, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("bash could not complete %q: %v\n%s", strings.Join(words, " "), err, out)
	}
	return splitCompletionOutput(string(out))
}

// fishCandidates asks fish what it would insert for a command line. complete -C is the
// non-interactive entry to the same machinery the Tab key uses.
func fishCandidates(t *testing.T, line string) []string {
	t.Helper()
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Skip("fish is not available to drive the completion script")
	}
	out, err := exec.Command(fish, "-c",
		`source $argv[1]; complete -C $argv[2]`, completionFish, line).CombinedOutput()
	if err != nil {
		t.Fatalf("fish could not complete %q: %v\n%s", line, err, out)
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		name, _, _ := strings.Cut(line, "\t")
		// fish lists an option with an optional value both as `--opt` and as
		// `--opt=`, the second one being the entry that starts the value
		// completion. They are the same option for this comparison.
		name = strings.TrimSuffix(name, "=")
		names = append(names, name)
	}
	return names
}

// wordsForMode builds the command line of a completion request: the mode option, when
// the test is not in the removal mode, and the current word.
func wordsForMode(m mode, current string) []string {
	words := []string{progName}
	if m != modeRemove {
		words = append(words, modeOptionID(m))
	}
	return append(words, current)
}

func compareOptionSets(t *testing.T, what string, got map[string]bool, want map[string]bool) {
	t.Helper()
	var missing, extra []string
	for name := range want {
		if !got[name] {
			missing = append(missing, name)
		}
	}
	for name := range got {
		if !want[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("%s: the completion does not offer %v", what, missing)
	}
	if len(extra) > 0 {
		t.Errorf("%s: the completion offers options this mode rejects: %v", what, extra)
	}
}

func TestBashCompletionFollowsTheOptionTable(t *testing.T) {
	for _, m := range []mode{modeRemove, modeList, modeRestore, modePurge, modeFSCK, modeInit} {
		t.Run(m.String(), func(t *testing.T) {
			got := completionSet(bashCandidates(t, wordsForMode(m, "--")...))
			compareOptionSets(t, "bash "+m.String(), got, completionLongSpellings(m))
		})
	}
}

func TestBashCompletionOffersTheShortOptions(t *testing.T) {
	got := completionSet(bashCandidates(t, progName, "-"))
	for name := range completionShortSpellings() {
		if !got[name] {
			t.Errorf("bash does not offer the short option %s", name)
		}
	}
}

func TestBashCompletionCompletesOptionValues(t *testing.T) {
	interactive := []string{}
	for _, group := range interactiveValues {
		for _, when := range group {
			interactive = append(interactive, "--interactive="+when)
		}
	}
	got := completionSet(bashCandidates(t, progName, "--interactive="))
	compareOptionSets(t, "bash --interactive", got, completionSet(interactive))

	got = completionSet(bashCandidates(t, progName, "--preserve-root="))
	compareOptionSets(t, "bash --preserve-root", got, completionSet([]string{"--preserve-root=all"}))

	// The state list is the one the --list mode accepts (listStateValues), not a
	// second copy kept for the completion.
	wantState := map[string]bool{}
	for _, s := range listStateValues {
		wantState["--state="+s] = true
	}
	gotState := completionSet(bashCandidates(t, progName, "--list", "--state="))
	compareOptionSets(t, "bash --state", gotState, wantState)
}

func TestFishCompletionFollowsTheOptionTable(t *testing.T) {
	for _, m := range []mode{modeRemove, modeList, modeRestore, modePurge, modeFSCK, modeInit} {
		t.Run(m.String(), func(t *testing.T) {
			line := strings.Join(wordsForMode(m, "--"), " ")
			got := completionSet(fishCandidates(t, line))
			compareOptionSets(t, "fish "+m.String(), got, completionLongSpellings(m))
		})
	}
}

func TestFishCompletionOffersTheShortOptions(t *testing.T) {
	got := completionSet(fishCandidates(t, progName+" -"))
	for name := range completionShortSpellings() {
		if !got[name] {
			t.Errorf("fish does not offer the short option %s", name)
		}
	}
}

func TestFishCompletionCompletesOptionValues(t *testing.T) {
	wantInteractive := map[string]bool{}
	for _, group := range interactiveValues {
		for _, when := range group {
			wantInteractive["--interactive="+when] = true
		}
	}
	got := completionSet(fishCandidates(t, progName+" --interactive="))
	compareOptionSets(t, "fish --interactive", got, wantInteractive)

	got = completionSet(fishCandidates(t, progName+" --preserve-root="))
	compareOptionSets(t, "fish --preserve-root", got, completionSet([]string{"--preserve-root=all"}))

	got = completionSet(fishCandidates(t, progName+" --list --state="))
	want := map[string]bool{}
	for _, s := range listStateValues {
		want["--state="+s] = true
	}
	compareOptionSets(t, "fish --state", got, want)
}

// TestZshCompletionNamesEveryOption covers the option surface without running zsh's
// completion widget: the names are in the _arguments specifications, and a name that
// is not there cannot be offered by any widget.
func TestZshCompletionNamesEveryOption(t *testing.T) {
	text := readCompletionScript(t, completionZsh)
	for _, spec := range optionTable {
		if spec.hidden {
			continue
		}
		if spec.long != "" && !strings.Contains(text, "--"+spec.long) {
			t.Errorf("zsh does not name the option --%s", spec.long)
		}
		for i := 0; i < len(spec.shorts); i++ {
			short := "-" + string(spec.shorts[i])
			pattern := `(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(short) + `([^A-Za-z0-9_-]|$)`
			if !regexp.MustCompile(pattern).MatchString(text) {
				t.Errorf("zsh does not name the option %s", short)
			}
		}
	}
}

func TestCompletionScriptsHideTheTestOption(t *testing.T) {
	for _, path := range []string{completionBash, completionZsh, completionFish} {
		if strings.Contains(readCompletionScript(t, path), "presume") {
			t.Errorf("%s names the hidden option ---presume-input-tty (FR-58)", path)
		}
	}
}

// TestCompletionCompletesPaths covers the other half of FR-59: the value of --fs (and
// --path, --to) and the operands of the removal mode are paths, and --init takes a
// directory. The test runs in src/, so main.go is the name both scripts must offer.
func TestBashCompletionCompletesPaths(t *testing.T) {
	values := bashCandidates(t, progName, "--list", "--fs=")
	if len(values) == 0 {
		t.Fatal("bash offers no path after --list --fs=")
	}
	for _, name := range values {
		if !strings.HasPrefix(name, "--fs=") {
			t.Errorf("bash offered %q for --fs=, want the --fs= prefix", name)
		}
	}
	operands := completionSet(bashCandidates(t, progName, ""))
	if !operands["main.go"] {
		t.Errorf("bash does not complete a removal operand with a file name")
	}
	restored := completionSet(bashCandidates(t, progName, "--restore", ""))
	if !restored["main.go"] {
		t.Errorf("bash does not complete a --restore source path with a file name")
	}
}

// TestBashCompletionKeepsValuesInTheirMode is the FR-2b half of the value completion:
// a value is offered only where the option that takes it is accepted.
func TestBashCompletionKeepsValuesInTheirMode(t *testing.T) {
	cases := []struct {
		name  string
		words []string
	}{
		{"--interactive with --list", []string{progName, "--list", "--interactive="}},
		{"--fs without --list", []string{progName, "--fs="}},
		{"--state with --purge", []string{progName, "--purge", "--state="}},
		{"--path with --list", []string{progName, "--list", "--path="}},
		{"--to with --purge", []string{progName, "--purge", "--to="}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := bashCandidates(t, c.words...); len(got) != 0 {
				t.Errorf("bash offered %v where the parser refuses the option", got)
			}
		})
	}
}

func TestFishCompletionCompletesPaths(t *testing.T) {
	values := fishCandidates(t, progName+" --list --fs=")
	if len(values) == 0 {
		t.Fatal("fish offers no path after --list --fs=")
	}
	for _, name := range values {
		if !strings.HasPrefix(name, "--fs=") {
			t.Errorf("fish offered %q for --fs=, want the --fs= prefix", name)
		}
	}
	operands := completionSet(fishCandidates(t, progName+" "))
	if !operands["main.go"] {
		t.Errorf("fish does not complete a removal operand with a file name")
	}
	restored := completionSet(fishCandidates(t, progName+" --restore "))
	if !restored["main.go"] {
		t.Errorf("fish does not complete a --restore source path with a file name")
	}
}

// TestCompletionScriptsParseInTheirShells is the syntax check. The shells are part of
// the gate image, so a script the gate cannot parse is red; bash, zsh and fish each
// have a no-execute mode for exactly this.
func TestCompletionScriptsParseInTheirShells(t *testing.T) {
	scripts := []struct {
		shell string
		flag  string
		path  string
	}{
		{"bash", "-n", completionBash},
		{"zsh", "-n", completionZsh},
		{"fish", "-n", completionFish},
	}
	for _, s := range scripts {
		t.Run(s.shell, func(t *testing.T) {
			shell, err := exec.LookPath(s.shell)
			if err != nil {
				t.Skipf("%s is not available to parse its completion script", s.shell)
			}
			if out, err := exec.Command(shell, s.flag, s.path).CombinedOutput(); err != nil {
				t.Errorf("%s -n %s: %v\n%s", s.shell, s.path, err, out)
			}
		})
	}
}
