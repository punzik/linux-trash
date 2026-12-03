#!/usr/bin/env python3
"""Mutant runner for the `trash` test suite.

Why this lives in the repository and not in /tmp: a runner that edits the working tree
leaves mutated code behind when it is killed, and any `go test` running at that moment
reports on mutant code rather than on the project (this happened in the review of 1c4,
round 2 — a `-count=1` there returned FAIL on a live mutant, not on the tree). /tmp is
also not durable: one power loss and the runner and its matrix are gone while the report
still points at them.

Rules this runner implements, all of them lessons from reviews:

  * it never writes into the repository — the mutation is applied to a copy in a private
    directory under /tmp, and the hash of `src/*.go` of the repository is printed before
    and after the run to prove it;
  * a mutation pattern must occur exactly once in its file. "At least once" replaces the
    first occurrence and can silently mutate something else;
  * a mutant that creates files in the shared filesystem roots (M13/M14 create a basket
    and a fixture directory in /dev/shm by construction) must not leave them behind: the
    listing of /dev/shm, /tmp and /var/tmp is taken before the run and exactly what
    appeared is removed afterwards — except a basket with records in its index, which is
    data (NFR-4) and is kept with a message;
  * the copy is hashed *after* it is made. Hashing it before the copy compares a leftover
    of an earlier run with today's tree, which is a check that passes or fails by accident;
  * on a normal exit the runner removes its own scratch (`/tmp/trash-mutants-tree`,
    `/tmp/trash-mutants-bak`). They are ~1.3 MB of the repository's source, they are not
    visible to the shared-root gate check (which looks for baskets, not for directories),
    and a stale copy is exactly what the "hash after the copy" rule exists to catch — so
    the cheapest fix is not to leave one behind. A killed run still leaves them, which is
    why the hash of the copy is printed against the hash of the repository every run.

Usage:
    scripts/mutants.py            # the whole matrix
    scripts/mutants.py M3 M12     # only the named mutants
"""

import os
import re
import shutil
import subprocess
import sys

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TREE = "/tmp/trash-mutants-tree"
BAK = "/tmp/trash-mutants-bak"
SHARED = ["/dev/shm", "/tmp", "/var/tmp"]

# (name, file, pattern, replacement, test flag)
MUTANTS = [
    ("M1-nothing-refused", "src/refusal.go",
     "return errno == syscall.EINVAL || errno == syscall.EOPNOTSUPP",
     "return false", ""),
    ("M2-everything-refused", "src/refusal.go",
     "return errno == syscall.EINVAL || errno == syscall.EOPNOTSUPP",
     "return true", ""),
    ("M3-force-ignores-the-mark", "src/checks.go",
     "\tif e.moveRefused {\n\t\treturn false\n\t}\n", "", ""),
    ("M4-refusal-loses-the-operation-name", "src/refusal.go",
     'return fmt.Sprintf("filesystem refused the non-replacing rename (%s)", errnoReason(errno))',
     'return fmt.Sprintf("(%s)", errnoReason(errno))', ""),
    ("M5-refusal-drops-the-errno", "src/refusal.go",
     "return &operandError{arg: arg, errno: errno, reason: refusedRenameReason(errno), moveRefused: true}",
     "return &operandError{arg: arg, reason: refusedRenameReason(errno), moveRefused: true}", ""),
    ("M6-refusal-case-removed", "src/refusal.go",
     "\tcase refusedByTheFilesystem(errno):\n\t\treturn false, refusedMoveError(arg, errno)\n", "", ""),
    ("M7-refusal-retries", "src/refusal.go",
     "\tcase refusedByTheFilesystem(errno):\n\t\treturn false, refusedMoveError(arg, errno)\n",
     "\tcase refusedByTheFilesystem(errno):\n\t\treturn true, nil\n", ""),
    ("M8-refusal-is-plain-errno", "src/refusal.go",
     "\t\treturn false, refusedMoveError(arg, errno)",
     "\t\treturn false, &operandError{arg: arg, errno: errno}", ""),
    ("M9-everything-retries", "src/refusal.go",
     "\tcase errno == syscall.EEXIST || errno == syscall.ENOTEMPTY:",
     "\tcase true:", ""),
    ("M10-collision-is-an-error", "src/refusal.go",
     "\tcase errno == syscall.EEXIST || errno == syscall.ENOTEMPTY:\n\t\treturn true, nil\n",
     "\tcase errno == syscall.EEXIST || errno == syscall.ENOTEMPTY:\n\t\treturn false, &operandError{arg: arg, errno: errno}\n", ""),
    ("M11-taken-name-stops-the-loop", "src/move.go",
     "\t\tcase err == nil:\n\t\t\tcontinue\n",
     "\t\tcase err == nil:\n\t\t\treturn \"\", &operandError{arg: ref.arg, errno: syscall.EEXIST}\n", ""),
    # The one that survives, and survives honestly: the EEXIST door needs a second process.
    ("M12-loop-ignores-the-verdict", "src/move.go",
     "\t\tretry, failure := renameVerdict(ref.arg, rerr)\n\t\tif retry {",
     "\t\t_, failure := renameVerdict(ref.arg, rerr)\n\t\tif false {", ""),
    ("M13-fixture-returns-shared-root", "src/move_test.go",
     "\t\treturn sub\n", "\t\treturn cand\n", ""),
    ("M14-fixture-leaves-its-dir", "src/move_test.go",
     "\t\tt.Cleanup(func() {\n\t\t\tif err := os.RemoveAll(sub); err != nil {\n\t\t\t\tt.Logf(\"cleanup %s: %v\", sub, err)\n\t\t\t}\n\t\t})\n", "",
     "-count=2"),
    ("M15-refusal-drops-EOPNOTSUPP", "src/refusal.go",
     "return errno == syscall.EINVAL || errno == syscall.EOPNOTSUPP",
     "return errno == syscall.EINVAL", ""),
    ("M16-composition-loses-the-chain", "src/move.go",
     'return fmt.Errorf("%w (and the index could not be updated: %s)", opErr, journalErr)',
     'return fmt.Errorf("%s (and the index could not be updated: %s)", opErr, journalErr)', ""),

    # 1d1: the leading-hyphen hint (FR-7, AC-26). Each of these is a way the line could
    # be printed and still leave the user with wrong advice.
    ("M17-hint-never-attached", "src/main.go",
     "\tattachLeadingHyphenHint(err, argv)\n", "", ""),
    ("M18-hint-prints-after-try-help", "src/messages.go",
     "\tif errors.As(err, &ue) && ue.hint != \"\" {\n\t\tfmt.Fprintln(stderr, ue.hint)\n\t}\n\tif !standsAlone(err) {\n\t\tfmt.Fprintln(stderr, tryHelp)\n\t}\n",
     "\tif !standsAlone(err) {\n\t\tfmt.Fprintln(stderr, tryHelp)\n\t}\n\tif errors.As(err, &ue) && ue.hint != \"\" {\n\t\tfmt.Fprintln(stderr, ue.hint)\n\t}\n", ""),
    ("M19-hint-stops-at-end-of-options", "src/hyphen.go",
     "\t\tif len(arg) < 2 || !strings.HasPrefix(arg, \"-\") {\n",
     "\t\tif arg == \"--\" {\n\t\t\treturn \"\"\n\t\t}\n\t\tif len(arg) < 2 || !strings.HasPrefix(arg, \"-\") {\n", ""),
    ("M20-hint-cuts-at-equals", "src/hyphen.go",
     "\t\tif _, err := lstatPath(\"./\" + arg); err != nil {\n",
     "\t\tname, _, _ := strings.Cut(arg, \"=\")\n\t\tif _, err := lstatPath(\"./\" + name); err != nil {\n", ""),
    ("M21-hint-accepts-a-bare-dash", "src/hyphen.go",
     "\t\tif len(arg) < 2 || !strings.HasPrefix(arg, \"-\") {\n",
     "\t\tif len(arg) < 1 || !strings.HasPrefix(arg, \"-\") {\n", ""),
    # M22 keeps its meaning after the 1d review changed the line (F-4): the `./` is not
    # punctuation, it is what stops the suggested `trash -foo` from being parsed as an
    # option again. Dropped along the way: M23 (the file half unquoted) — after D-26 a
    # mutant on the *wording* of a diagnostic is not worth a full test run, and the
    # consequence it stood for (the suggestion must name the file) is what
    # TestLeadingHyphenHintSuggestionNamesTheFile checks, with bash as the parser.
    ("M22-hint-loses-the-dot-slash", "src/hyphen.go",
     "\t\treturn fmt.Sprintf(\"Try '%s ./%s' to remove the file %s.\",\n\t\t\tprogName, quoteShellCommand(arg), quoteName(arg))",
     "\t\treturn fmt.Sprintf(\"Try '%s %s' to remove the file %s.\",\n\t\t\tprogName, quoteShellCommand(arg), quoteName(arg))", ""),

# The 2d ledger, in the order the 2d report lists it: `2d-m1` is the report's m1, and
# so on to `2d-m24`. The report's table in docs/stage2.md keeps the same numbering, so a
# finding in docs/reviews.md can be followed from either name. These rows exist because
# 2d's own ledger was first a script under gitignored work/ — a report that cites a
# command the repository cannot run is a claim, not evidence.

    ("2d-m1-all-check-gone", 'src/checks.go',
     '\tif err := checkPreserveRootAll(arg, &ref, pol); err != nil {\n\t\tref.close()\n\t\treturn ref, err\n\t}\n',
     '', ""), 
    ("2d-m2-all-comparison-never-fires", 'src/root.go',
     'if ref.st.Dev != parent.Dev {',
     'if ref.st.Dev != parent.Dev && false {', ""), 
    ("2d-m3-all-comparison-always-fires", 'src/root.go',
     'if ref.st.Dev != parent.Dev {',
     'if ref.st.Dev == parent.Dev || true {', ""), 
    ("2d-m4-all-ignores-recursive", 'src/root.go',
     'if !pol.preserveAll || !pol.recursive {',
     'if !pol.preserveAll {', ""), 
    ("2d-m5-all-directory-guard-gone", 'src/root.go',
     'if ref.st.Mode&syscall.S_IFMT != syscall.S_IFDIR {',
     'if ref.st.Mode&syscall.S_IFMT != syscall.S_IFDIR && false {', ""), 
    ("2d-m6-parent-read-one-level-too-high", 'src/root.go',
     'parent, err := fstatFD(ref.dirFD)',
     'parent, err := fstatAt(ref.dirFD, "..")', ""), 
    ("2d-m7-all-ignores-the-policy", 'src/root.go',
     'if !pol.preserveAll || !pol.recursive {',
     'if false {', ""), 
    ("2d-m8-failsafe-never-fires", 'src/root.go',
     'if ref.st.Dev == pol.slash.dev && ref.st.Ino == pol.slash.ino {',
     'if false {', ""), 
    ("2d-m9-failsafe-identity-by-device-only", 'src/root.go',
     'if ref.st.Dev == pol.slash.dev && ref.st.Ino == pol.slash.ino {',
     'if ref.st.Dev == pol.slash.dev {', ""), 
    ("2d-m10-failsafe-without-recursive", 'src/root.go',
     'if pol.slash == nil || !pol.recursive {',
     'if pol.slash == nil {', ""), 
    ("2d-m11-no-preserve-root-keeps-the-pair", 'src/root.go',
     'if !s.o.recursive || !s.o.preserveRoot {',
     'if !s.o.recursive {', ""), 
    ("2d-m12-identity-of-slash-never-taken", 'src/root.go',
     's.pol.slash = &di',
     '_ = di', ""), 
    ("2d-m13-second-failsafe-line-reworded", 'src/root.go',
     '"use --no-preserve-root to override this failsafe"',
     '"use --no-preserve-root"', ""), 
    ("2d-m14-fr23-reason-reworded", 'src/checks.go',
     'reason: "filesystem root"',
     'reason: "is the filesystem root"', ""), 
    ("2d-m15-all-reason-reworded", 'src/root.go',
     "since it's on a different device",
     'on another device', ""), 
    ("2d-m16-all-pair-collapsed", 'src/root.go',
     '\t\t"and --preserve-root=all is in effect",\n',
     '', ""), 
    ("2d-m17-bad-value-refusal-grows-try-help", 'src/cli.go',
     'return newBareError("unrecognized --preserve-root argument: %s", quoteName(value))',
     'return newUsageError("unrecognized --preserve-root argument: %s", quoteName(value))', ""), 
    ("2d-m18-all-moved-before-fr22", 'src/checks.go',
     '\tif err := checkNotPseudoFS(arg, &ref); err != nil {',
     '\tif err := checkPreserveRootAll(arg, &ref, pol); err != nil {\n\t\tref.close()\n\t\treturn ref, err\n\t}\n\tif err := checkNotPseudoFS(arg, &ref); err != nil {', ""), 
    ("2d-m19-all-moved-after-fr23", 'src/checks.go',
     '\tif err := checkPreserveRootAll(arg, &ref, pol); err != nil {\n\t\tref.close()\n\t\treturn ref, err\n\t}\n\tif err := checkNotFileSystemRoot(arg, &ref); err != nil {\n\t\tref.close()\n\t\treturn ref, err\n\t}',
     '\tif err := checkNotFileSystemRoot(arg, &ref); err != nil {\n\t\tref.close()\n\t\treturn ref, err\n\t}\n\tif err := checkPreserveRootAll(arg, &ref, pol); err != nil {\n\t\tref.close()\n\t\treturn ref, err\n\t}\n', ""), 
    ("2d-m20-force-hides-the-failsafe-pair", 'src/move.go',
     '\tvar oe *operandError\n\tif !errors.As(err, &oe) {',
     '\tif _, ok := err.(*rootRefusal); ok {\n\t\treturn o.ignoreMissingFiles, true\n\t}\n\tvar oe *operandError\n\tif !errors.As(err, &oe) {', ""), 
    ("2d-m21-not-implemented-grows-try-help", 'src/messages.go',
     '\treturn errors.As(err, &be) || errors.Is(err, errNotImplemented)',
     '\treturn errors.As(err, &be)', ""), 
    ("2d-m22-preserve-root-all-never-reaches-the-policy", 'src/move.go',
     'preserveAll:   o.preserveRootAll,',
     'preserveAll:   false,', ""), 
    ("2d-m23-recursive-never-reaches-the-policy", 'src/move.go',
     'recursive:     o.recursive,',
     'recursive:     false,', ""), 
    ("2d-m24-no-preserve-root-takes-all-back", 'src/cli.go',
     '\t\t// FR-4, D-13: accepted, and it has no effect to have.',
     '\t\to.preserveRootAll = false\n\t\t// FR-4, D-13: accepted, and it has no effect to have.', ""), 
# 2e: --dry-run (FR-38). The option was parsed for two stages while nothing assigned
# o.dryRun: the flag was accepted and the operand moved for real, and no test could see it
# because none asked whether the file was still there. m1 is that hole; the rest are the
# read-only basket, the plan's name choice and the estimated name limit.
    ("2e-m1-option-never-assigned", 'src/cli.go',
     '\t\to.dryRun = true\n', '\t\to.dryRun = false\n', ""),
    ("2e-m2-plan-branch-never-taken", 'src/move.go',
     '\tif s.o.dryRun {\n\t\t// FR-38 ends the operand here.',
     '\tif false {\n\t\t// FR-38 ends the operand here.', ""),
    ("2e-m3-plan-branch-always-taken", 'src/move.go',
     '\tif s.o.dryRun {\n\t\t// FR-38 ends the operand here.',
     '\tif true {\n\t\t// FR-38 ends the operand here.', ""),
    ("2e-m4-read-only-opener-dropped", 'src/move.go',
     '\t\topener = openTrashDirsReadOnly\n', '\t\topener = openTrashDirs\n', ""),
    # Ask the per-user directory even when it is not there: the name limit then cannot be
    # read, and the plan is built on the assumed 255 - which the engine is required to
    # announce, and that announcement is what the test sees.
    ("2e-m5-name-limit-from-missing-basket", 'src/trashdir.go',
     '\tcase d.uidFD >= 0:', '\tcase true:', ""),
    ("2e-m6-estimate-noticed-per-operand", 'src/move.go',
     '\t\tif !s.guessedNameLimit {', '\t\tif true {', ""),
    # The plan asks the nearest existing ancestor for the device and the name limit; this
    # row takes the `.trash` ancestor away, which is the one that matters when `.trash` is
    # a mount point on another device and <uid> does not exist yet.
    ("2e-m7-destination-ancestor-dropped", 'src/trashdir.go',
     '\tcase d.trashFD >= 0:\n\t\treturn d.trashFD, d.trashPath',
     '\tcase d.trashFD >= 0 && false:\n\t\treturn d.trashFD, d.trashPath', ""),
    ("2e-m8-plan-probes-an-absent-basket", 'src/dryrun.go',
     '\tif b.dirs.absent {', '\tif false {', ""),
    ("2e-m9-plan-ignores-taken-names", 'src/dryrun.go',
     '\t\tcase err == nil:\n\t\t\tcontinue\n', '\t\tcase false:\n\t\t\tcontinue\n', ""),
    # Both verdicts of lookUpDir at once. Removing only one of them is an equivalent
    # mutant and survives: the function inspects the name with lstat semantics and then the
    # object it opened, and for a run with nothing racing it both questions get the same
    # answer. What deserves a row is the property - FR-26 keeps refusing an unusable basket
    # under --dry-run - and that property is owned by the pair, not by a line.
    # The comparison itself, in the form that leaves basketSt used: without it the refusal
    # of FR-21 has no source at all.
    ("2e-m11-destination-device-never-compared", 'src/move.go',
     '\tif basketSt.Dev != ref.st.Dev {', '\tif basketSt.Dev == ref.st.Dev && false {', ""),
    ("2e-m10-unsafe-basket-checks-gone", 'src/trashdir.go', [
        ('\t\tif err := check(displayPath, st); err != nil {\n\t\t\treturn dirAbsent, err',
         '\t\tif err := check(displayPath, st); err != nil && false {\n\t\t\treturn dirAbsent, err'),
        ('\tif err := check(displayPath, opened); err != nil {\n\t\tcloseFD(fd)\n\t\treturn dirAbsent, err',
         '\tif err := check(displayPath, opened); err != nil && false {\n\t\tcloseFD(fd)\n\t\treturn dirAbsent, err'),
    ], ""),
]


def tree_hash(d):
    """The same command the gate uses, so the number in the log is the one a reviewer
    recomputes with `md5sum src/*.go | md5sum`."""
    r = subprocess.run("md5sum src/*.go | md5sum", shell=True, cwd=d,
                       capture_output=True, text=True)
    return (r.stdout or "?").split()[0]


def shared_listing():
    got = set()
    for root in SHARED:
        try:
            for name in os.listdir(root):
                got.add(os.path.join(root, name))
        except OSError:
            pass
    return got


def clean_created(before):
    """Remove what this run created in the shared roots — and only fixture-shaped paths.
    A basket with records in its index is data (NFR-4): it is kept and said so."""
    for p in sorted(shared_listing() - before):
        if not re.search(r"/(\.trash|trash-crossdev-\d+|trash-(entry|decline|refusal)-test-\d+)$", p):
            continue
        idx = os.path.join(p, "index.jsonl")
        try:
            if os.path.getsize(idx) > 0:
                print("   KEEP %s: %s has records — a basket with a journal is data, not litter"
                      % (p, idx), flush=True)
                continue
        except OSError:
            pass
        subprocess.run(["rm", "-rf", p])
        print("   cleaned %s (created by this run)" % p, flush=True)


# What the copy leaves out: the reference clones (hundreds of MB, no Go code), the
# repository metadata, and the build output the gate builds itself.
SKIP = shutil.ignore_patterns("work", ".git", "trash")



# normalise gives every row the same shape: (name, path, edits, note, counts). The usual
# row is written as (name, path, pattern, replacement, counts), which is what most of the
# matrix needs; a row whose third element is a list carries several (pattern, replacement)
# pairs and no counts field, and is padded here so that nothing downstream has to know
# which shape it got.
def normalise(rows):
    out = []
    for m in rows:
        if isinstance(m[2], list):
            name, path, edits, counts = m
            out.append((name, path, edits, "", counts))
        else:
            name, path, pattern, replacement, counts = m
            out.append((name, path, [(pattern, replacement)], "", counts))
    return out


MUTANTS = normalise(MUTANTS)

def fresh_tree():
    """A copy of the repository the suite can actually run in.

    It used to copy `src`, `scripts`, `testdata` and `go.mod`, and that made the runner
    blind: two tests read files outside those directories — TestVersionBanner reads
    `../LICENSE`, TestAC3RulesHaveSpecRows reads `../docs/requirements.md` — so in the
    copy they failed whatever the mutant did, and every mutant came out KILLED. A runner
    that cannot report a survivor does not measure anything; the matrix built on it says
    more about the copy than about the tests. So: the whole tree, minus what cannot be
    part of a build.
    """
    for d in (TREE, BAK):
        if os.path.exists(d):
            shutil.rmtree(d)
    shutil.copytree(REPO, TREE, ignore=SKIP)
    os.makedirs(BAK)


def apply_mut(m):
    """Return an error string if the mutation cannot be applied safely.

    A row is either (name, path, pattern, replacement, note) or, when one property is not
    owned by a single line, (name, path, [(pattern, replacement), ...], note). The second
    shape exists for the double checks of lookUpDir: removing one verdict there changes
    nothing, so the mutant that measures the property has to remove both.
    """
    tgt = os.path.join(TREE, m[1])
    shutil.copy(tgt, os.path.join(BAK, os.path.basename(m[1])))
    edits = m[2] if isinstance(m[2], list) else [(m[2], m[3])]
    s = open(tgt).read()
    for pattern, replacement in edits:
        n = s.count(pattern)
        if n == 0:
            return "PATTERN-NOT-FOUND"
        if n > 1:
            return "PATTERN-NOT-UNIQUE (%d occurrences)" % n
        s = s.replace(pattern, replacement, 1)
    open(tgt, "w").write(s)
    return None


def restore():
    for f in os.listdir(BAK):
        shutil.copy(os.path.join(BAK, f), os.path.join(TREE, "src", f))
    shutil.rmtree(BAK)
    os.makedirs(BAK)


def run_tests(mut_name):
    counts = mut_name[4] or "-count=1"
    env = dict(os.environ)
    env["GOFLAGS"] = "-mod=mod"
    try:
        r = subprocess.run(["go", "test", "./src/", counts], cwd=TREE,
                           capture_output=True, text=True, env=env, timeout=1800)
    except subprocess.TimeoutExpired:
        return "TIMEOUT", []
    out = (r.stdout or "") + (r.stderr or "")
    if r.returncode == 0:
        return "SURVIVED", []
    if "[build failed]" in out or "cannot use" in out or "declared and not used" in out or "undefined:" in out:
        return "TREE-BROKEN", []
    return "KILLED", sorted(set(re.findall(r"--- FAIL: (Test\w+)", out)))


def main():
    wanted = sys.argv[1:]
    matrix = [m for m in MUTANTS if not wanted or any(m[0].startswith(w) for w in wanted)]
    before = shared_listing()
    fresh_tree()
    repo_hash = tree_hash(REPO)
    print("repo src/*.go md5: %s" % repo_hash, flush=True)
    # After the copy, not before: the hash of the copy has to be compared with the hash of
    # the repository. Printed before the copy this compares a leftover of an earlier run.
    tree = tree_hash(TREE)
    print("tree src/*.go md5: %s  %s" % (tree, "(must equal the repo hash: this is what the run mutates)"
                                          if tree == repo_hash else "*** DIFFERS FROM THE REPO ***"),
          flush=True)

    killed = survived = broken = 0
    survivors = []
    for m in matrix:
        err = apply_mut(m)
        if err:
            print("=== %s: %s" % (m[0], err), flush=True)
            broken += 1
            restore()
            continue
        status, tests = run_tests(m)
        clean_created(before)
        print("=== %s: %s%s" % (m[0], status, ("" if not tests else " by %s" % tests)), flush=True)
        if status == "KILLED":
            killed += 1
        elif status == "SURVIVED":
            survived += 1
            survivors.append(m[0])
        else:
            broken += 1
        restore()

    print("\n--- summary ---", flush=True)
    print("killed  : %d of %d" % (killed, len(matrix)), flush=True)
    print("survived: %s" % (survivors or "none"), flush=True)
    print("broken  : %d" % broken, flush=True)
    after = tree_hash(REPO)
    print("repo src/*.go md5 after : %s  %s" % (after, "(must equal the value above: the runner never writes here)"
                                                if after == repo_hash else "*** THE RUNNER WROTE INTO THE REPO ***"),
          flush=True)
    clean_created(before)
    drop_scratch()


def drop_scratch():
    """Remove the runner's own scratch directories (only the two it names itself)."""
    for path in (TREE, BAK):
        if path.startswith("/tmp/trash-mutants-") and os.path.isdir(path):
            shutil.rmtree(path, ignore_errors=True)
            print("scratch removed: %s" % path, flush=True)


main()
