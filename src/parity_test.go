package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// AC-3: the parity harness. It builds the program the way the gate does, runs
// every case of the golden corpus in testdata/rm-baseline against it, and
// compares the answer the way AC-3 words it: exit code exact, channel exact, and
// text compared line by line, byte by byte, with the number and the order of the
// lines preserved.
//
// The only thing allowed to differ is a difference §11 records, and each of those
// is a named rule (parityRule in parityrules_test.go). Two things follow from
// that and both are checked here:
//
//   - a difference with no rule is a failed case;
//   - a rule that removes nothing is a failed run, because it would be a rule
//     written against a difference this program does not have.
//
// Cases the build cannot be compared with yet are not listed by hand. A case is
// waiting exactly when the program itself answers `not implemented` for its
// arguments, which is the same sign the binary gives the user, so the waiting
// list cannot disagree with the behaviour it describes.

// parityCase is one corpus case together with the answer this build gave it.
type parityCase struct {
	*baselineCase

	scratch string // the directory it ran in, declared a filesystem root
	uidPath string // this case's basket: <scratch>/.trash/<uid>
	stdout  []byte
	stderr  []byte
	exit    int
}

// TestAC3ParityCorpus is the AC-3 gate: one subtest per corpus case, then the
// accounting (which rule explained what, which cases are still waiting).
func TestAC3ParityCorpus(t *testing.T) {
	bin := buildParityBinary(t)

	// The harness declares the scratch a filesystem of its own, so a basket can
	// only ever appear inside it. This is the safety net for that claim: new entries at
	// the real basket of the tree the scratch sits on mean the synthetic table did not
	// take, and the test would be leaving litter on the machine. What is compared is the
	// CONTENT of that basket, not whether it exists: a machine that already has a
	// basket must not lose the check (the first version of this skipped it in exactly
	// that case, and a leftover /tmp/.trash hid a real leak for a whole gate run).
	realRoot := realBasketRootOf(t, t.TempDir())
	before := basketSnapshot(t, realRoot)

	used := map[string][]string{}
	var waiting []string
	total := 0
	// The cases write into `used` from their own goroutines, so the map has an owner.
	// Everything else belongs to this function alone: `waiting` and `total` are filled
	// by the loop below, which runs before any parallel case starts.
	var usedMu sync.Mutex

	// The accounting is a cleanup, not the tail of the function. A parallel subtest
	// starts only once the parent function has returned, so a check written below the
	// loop would compare an empty `used` against an empty corpus and call that AC-3 —
	// green because it read the answers before the questions were asked. A cleanup runs
	// after every subtest of the test is over, which is the first moment these numbers
	// mean anything, and an Errorf there still fails the test.
	t.Cleanup(func() { reportParityCorpus(t, used, waiting, total, realRoot, before) })

	for _, c := range loadBaselineAll(t) {
		total++
		if reason, ok := parityWaiting(c); ok {
			waiting = append(waiting, c.Case+" (waits for "+reason+")")
			t.Run(c.Case, func(t *testing.T) {
				t.Skipf("this build answers `not implemented` for the case's arguments: %s", reason)
			})
			continue
		}
		t.Run(c.Case, func(t *testing.T) {
			// The cases are independent: each one gets a scratch of its own, a mount
			// table of its own, and the program is built once, above. This is the most
			// expensive test in the suite — one run of the program per case — and run
			// serially it cost more than the rest of the suite together.
			t.Parallel()
			pc := runParityCase(t, bin, c)
			rules, problem := pc.compare()
			usedMu.Lock()
			defer usedMu.Unlock()
			for _, r := range rules {
				if !contains(used[r], c.Case) {
					used[r] = append(used[r], c.Case)
				}
			}
			if problem != "" {
				t.Errorf("%s", problem)
			}
		})
	}
}

// reportParityCorpus is what the corpus leaves behind: which rule explained what, which
// cases are still waiting, and whether the harness kept its litter inside the scratch.
// It runs as a cleanup of TestAC3ParityCorpus, once every case has finished — reading
// `used` here needs no lock exactly because the cases that wrote it are done.
func reportParityCorpus(t *testing.T, used map[string][]string, waiting []string,
	total int, realRoot string, before map[string]bool) {
	// A rule nobody used was written against a difference that does not exist,
	// and AC-3 does not allow a rule without a row in §11 either.
	for _, r := range parityRules {
		if len(used[r.id]) == 0 {
			t.Errorf("rule %s (%s) explained nothing in the corpus: it is either dead or wrong", r.id, r.dev)
		}
	}

	t.Logf("AC-3: %d of %d case(s) compared against the recorded baseline, %d waiting",
		total-len(waiting), total, len(waiting))
	t.Log("AC-3 comparison rules, cases each one explained:")
	for _, r := range parityRules {
		cases := append([]string{}, used[r.id]...)
		sort.Strings(cases)
		t.Logf("  %-9s %-5s %3d case(s): %s", r.id, r.dev, len(cases), strings.Join(cases, " "))
	}
	t.Logf("AC-3 waiting list, %d of %d case(s):", len(waiting), total)
	for _, w := range waiting {
		t.Logf("  %s", w)
	}
	// The list used to be a log line on purpose: through 2b…2e it named the options the
	// stage had not built yet, and failing on them would have made every sub-stage red
	// for a reason the plan already knew. The stage-2 gate (docs/requirements.md §15,
	// docs/stage2.md §3 "2f") is where that grace ends — the list is required to be
	// empty, and a log line cannot require anything. From here on a case can join the
	// list only by an option *losing* its implementation, which is exactly the regression
	// this is worth failing for.
	if len(waiting) > 0 {
		t.Errorf("the AC-3 waiting list must be empty at the stage-2 gate, %d case(s) are waiting: %s",
			len(waiting), strings.Join(waiting, "; "))
	}

	if grown := newBasketEntries(before, basketSnapshot(t, realRoot)); len(grown) > 0 {
		t.Errorf("the run wrote into the real basket %s: %d new entr%s, first %s — the synthetic mount table "+
			"did not keep the basket inside the scratch",
			filepath.Join(realRoot, trashDirName), len(grown), plural(len(grown), "y", "ies"), grown[0])
	}
}

// basketSnapshot lists the entries of a real basket up to the object level
// (<root>/.trash, <root>/.trash/<uid>, and what is inside it).
func basketSnapshot(t *testing.T, root string) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	base := filepath.Join(root, trashDirName)
	addNames(t, seen, base, 2)
	return seen
}

func addNames(t *testing.T, into map[string]bool, dir string, depth int) {
	t.Helper()
	if depth < 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		into[path] = true
		if e.IsDir() {
			addNames(t, into, path, depth-1)
		}
	}
}

func newBasketEntries(before, after map[string]bool) []string {
	var added []string
	for name := range after {
		if !before[name] {
			added = append(added, name)
		}
	}
	sort.Strings(added)
	return added
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// parityWaiting reports whether this build cannot be compared with the case yet,
// and says what it waits for. The sign is the program's own: parseArgs answers
// errNotImplemented for an option that parses but has no behaviour, which is
// exactly the answer the user gets (FR-30), so a case cannot be quietly dropped
// from the comparison by a list nobody maintains.
func parityWaiting(c *baselineCase) (string, bool) {
	if _, err := parseArgs(c.args); !errors.Is(err, errNotImplemented) {
		return "", false
	}
	ids := parityUnimplementedOptions(c.args)
	if len(ids) == 0 {
		// The parser refused the invocation as unimplemented but no option in the
		// argv is unimplemented: that is a different bug, and naming nothing would
		// hide it, so say what was seen rather than guess.
		return "an unimplemented option the harness cannot name", true
	}
	return strings.Join(ids, ", "), true
}

// parityUnimplementedOptions names the options of the argv that this build acts on
// neither (--help and --version are options that do act, FR-6) nor refuses for a
// reason of their own.
func parityUnimplementedOptions(args []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, arg := range args {
		if arg == "--" {
			break // everything after it is an operand
		}
		var ids []string
		switch {
		case strings.HasPrefix(arg, "--") && len(arg) > 2:
			name, _, _ := strings.Cut(arg[2:], "=")
			if spec := optionByLong(name); spec != nil {
				ids = []string{spec.id}
			}
		case len(arg) > 1 && arg[0] == '-':
			for k := 1; k < len(arg); k++ {
				if spec := optionByShort(arg[k]); spec != nil {
					ids = append(ids, spec.id)
				}
			}
		}
		for _, id := range ids {
			if implementedOptions[id] || specialOption(id) || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// buildParityBinary builds the program with the command the gate uses. The corpus
// compares the built binary, not the package in memory: AC-3 is about what the
// user runs, including how it splits its output between the two streams.
func buildParityBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "trash-parity")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build -o %s: %v: %s", bin, err, out)
	}
	return bin
}

// runParityCase prepares the case's tree, runs the program in it and records the
// answer. The scratch is declared a filesystem root in a synthetic mount table so
// that the basket the case creates lands inside it: on /tmp or /dev/shm a real
// `.trash` would be litter on the machine and, worse, a basket the next test
// would find and refuse (FR-26).
func runParityCase(t *testing.T, bin string, c *baselineCase) *parityCase {
	t.Helper()
	// The scratch is a directory of its own inside the case's temporary directory,
	// and the mount table sits next to it: nothing the case does can reach the
	// table, and nothing of the table is left behind when the case is over.
	base := t.TempDir()
	table := filepath.Join(base, "mountinfo")
	pc := &parityCase{baselineCase: c, scratch: filepath.Join(base, "fs")}
	if err := os.Mkdir(pc.scratch, 0o700); err != nil {
		t.Fatal(err)
	}

	// Registered before anything the setup can do to the tree, and cleanups run
	// LIFO, so this repairs a directory the setup chmod 000 before TempDir removes
	// the tree.
	t.Cleanup(func() {
		cmd := exec.Command("bash", "-c", "chmod -R u+rwX . 2>/dev/null")
		cmd.Dir = base
		_ = cmd.Run()
	})

	if setup := string(decodeB64(t, c.SetupB64, c.path)); strings.TrimSpace(setup) != "true" {
		if out, err := runInDir(pc.scratch, "bash", "-c", setup); err != nil {
			t.Fatalf("setup: %v: %s", err, out)
		}
	}

	// The path the program resolves an operand to is canonical (it reads the
	// directory back through /proc/self/fd), so the mount table has to name the
	// canonical path too or no mount point would ever cover an operand.
	root := canonicalPath(t, pc.scratch)
	var st syscall.Stat_t
	if err := syscall.Stat(root, &st); err != nil {
		t.Fatalf("stat scratch: %v", err)
	}
	pc.uidPath = filepath.Join(root, trashDirName, strconv.Itoa(os.Getuid()))

	if err := os.WriteFile(table, []byte(parityMountTable(t, root, st.Dev)), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, c.args...)
	cmd.Dir = pc.scratch
	// LC_ALL=C for the same reason the corpus was recorded with it, and only the
	// mount table of the fixture on top of it: an inherited TRASH_MOUNTINFO or
	// TRASH_DIRNAME would compare this build against a filesystem nobody declared.
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"), "TRASH_MOUNTINFO=" + table}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// A nil Stdin is /dev/null: the cases were recorded with no terminal, so the
	// prompts that need one are on the waiting list, not in the comparison.
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("run %s: %v", bin, err)
		}
		pc.exit = ee.ExitCode()
	}
	pc.stdout, pc.stderr = []byte(stdout.String()), []byte(stderr.String())
	return pc
}

// parityMountTable writes a mount table with one entry: the scratch, on the
// device it really is on, as the root of its own filesystem. The type and the
// source are the ones the real table reports for that device, so the only thing
// the fixture changes is where the filesystem starts, not what it is.
//
// One consequence is worth naming: inside the case, the scratch *is* a filesystem
// root, so an operand that is the scratch itself would be refused as one (FR-23).
// No case of the corpus does that — the two that come closest, `.` and `dir/..`,
// are refused earlier by FR-5, which is the difference X-10 records — so the
// fixture does not decide the answer of any case it runs.
func parityMountTable(t *testing.T, scratch string, dev uint64) string {
	t.Helper()
	entries, err := readMountTable("/proc/self/mountinfo")
	if err != nil || len(entries) == 0 {
		t.Fatalf("the parity harness needs a readable mount table to declare %s a filesystem: %v", scratch, err)
	}
	real, err := fsRootFor(scratch, entries)
	if err != nil {
		t.Fatalf("no mount point covers %s: %v", scratch, err)
	}
	if pseudo := pseudoFSName(real.fsType); pseudo != "" {
		t.Fatalf("%s is on %s, a pseudo filesystem (FR-22): the corpus cannot be run there, point TMPDIR at an ordinary filesystem", scratch, pseudo)
	}
	return fmt.Sprintf("1 0 %s / %s rw,relatime - %s %s rw\n",
		devString(dev), escapeMountPath(scratch), real.fsType, real.source)
}

// escapeMountPath is the writing side of the mountinfo encoding (mountinfo(5):
// the bytes 0x20, 0x09, 0x0a and 0x5c are octal-escaped). A test temporary
// directory normally needs none of it, but a scratch path with a space in it
// would otherwise split the mount point into two fields, and the harness would
// have declared a filesystem nobody named.
func escapeMountPath(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		switch c := p[i]; c {
		case ' ', '\t', '\n', 0x5c:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// TestAC3EscapeMountPathRoundTrip pins the escaping against the reader the
// program uses: a mount point the parser cannot read back is a filesystem nobody
// declared, and the harness would then be comparing against a root that is not the
// scratch.
func TestAC3EscapeMountPathRoundTrip(t *testing.T) {
	for _, p := range []string{
		"/tmp/x/fs", "/tmp/a b/fs", "/tmp/a\tb/fs", "/tmp/a\\b/fs", "/tmp/one/two/three",
	} {
		if got := unescapeMountPath(escapeMountPath(p)); got != p {
			t.Errorf("escapeMountPath(%q) reads back as %q", p, got)
		}
	}
	if got := escapeMountPath("/tmp/a b"); !strings.Contains(got, "\\040") {
		t.Errorf("escapeMountPath did not escape the space: %q", got)
	}
}

// canonicalPath is EvalSymlinks with a test failure instead of an error: a
// scratch reached through a symlink would be resolved by the program to a path
// the mount table does not name.
func canonicalPath(t *testing.T, p string) string {
	t.Helper()
	got, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("resolve %s: %v", p, err)
	}
	return got
}

// realBasketRootOf is the filesystem root the program itself would pick for a
// directory when no synthetic table is in play.
func realBasketRootOf(t *testing.T, dir string) string {
	t.Helper()
	root, err := fsRootOf(canonicalPath(t, dir))
	if err != nil {
		t.Fatalf("filesystem root of %s: %v", dir, err)
	}
	return root.root
}

// TestAC3BasketSnapshotSeesNewEntriesOnly is the unit half of the sentinel: the run is
// guilty of what it added, and of nothing else. A pre-existing basket has to leave the
// check intact — the first version of the sentinel asked "does a basket exist" and went
// silent on a machine that already had one, which is how a real leak stayed unseen for a
// whole gate run (review 2b, round 2, major 1).
func TestAC3BasketSnapshotSeesNewEntriesOnly(t *testing.T) {
	root := t.TempDir()
	uid := filepath.Join(root, trashDirName, "1000")
	if err := os.MkdirAll(uid, 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(uid, "index.jsonl")
	if err := os.WriteFile(keep, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	before := basketSnapshot(t, root)
	if !before[keep] {
		t.Fatalf("the snapshot does not see the entry that was there before the run: %v", before)
	}
	if added := newBasketEntries(before, basketSnapshot(t, root)); len(added) != 0 {
		t.Fatalf("an untouched basket looks like litter: %v", added)
	}

	dropped := filepath.Join(uid, "261201120000-f")
	if err := os.WriteFile(dropped, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	added := newBasketEntries(before, basketSnapshot(t, root))
	if len(added) != 1 || added[0] != dropped {
		t.Fatalf("the object the run left behind is not reported: %v", added)
	}

	// A basket that does not exist at all must not be an error either: the empty
	// snapshot is what a clean machine looks like.
	missing := basketSnapshot(t, filepath.Join(root, "nowhere"))
	if len(missing) != 0 {
		t.Fatalf("a missing basket snapshot is %v, want empty", missing)
	}
}
