#!/usr/bin/env python3
"""Mutant runner for the `trash` test suite.

Why this lives in the repository and not in /tmp: a runner that edits the working tree
leaves mutated code behind when it is killed, and any `go test` running at that moment
reports on mutant code rather than on the project (this happened in the review of 1c4,
round 2 — a `-count=1` there returned FAIL on a live mutant, not on the tree). /tmp is
also not durable: one power loss and the runner and its matrix are gone while the report
still points at them.

Rules this runner implements, all of them lessons from reviews:

  * it runs only in the Docker gate and applies mutations to a fresh copy under /scratch;
    it prints the hash of the source tree before and after the run;
  * a mutation pattern must occur exactly once in its file. "At least once" replaces the
    first occurrence and can silently mutate something else;
  * M13/M14 deliberately break fixture isolation. Quarantine only their new, known
    fixture paths on the container's own tmpfs; let hygiene detect other leftovers;
  * the copy is hashed *after* it is made. Hashing it before the copy compares a leftover
    of an earlier run with today's tree, which is a check that passes or fails by accident;
  * the container and its scratch volume own the temporary files, even on failure.

Usage:
    scripts/gate.sh mutants            # the whole matrix
    scripts/gate.sh mutants M3 M12     # only the named mutants
"""

import os
import re
import shutil
import subprocess
import sys
import tempfile

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TREE = None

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
    ("M113-move-does-not-recheck-after-confirmation", "src/move.go",
     '\t// The answer may have taken a while, and the tree is not frozen meanwhile.\n\tif err := ref.checkSource(); err != nil {\n\t\treturn "", err\n\t}\n',
     '', ""),
    ("M114-move-does-not-recheck-before-rename", "src/move.go",
     '\t\tif err := ref.checkSource(); err != nil {\n\t\t\treturn "", recordMoveFailure(journal, staged, err, err)\n\t\t}\n',
     '', ""),
    # FR-29: strings.Fields splits on every Unicode space, but the kernel escapes only
    # space, tab, newline and backslash in a path. One mount point holding U+00A0 would
    # then be cut apart and the whole table rejected, silently turning the nested-mount
    # check off for every operand.
    ("M115-mountinfo-splits-on-unicode-whitespace", "src/mountinfo.go",
     '\tfields := strings.Split(s, " ")',
     '\tfields := strings.Fields(s)', ""),
    # A line that is only non-ASCII whitespace is not a blank line: skipping it would
    # drop a damaged line silently, the one answer a readable table must not give.
    ("M116-mountinfo-skips-a-line-of-unicode-whitespace", "src/mountinfo.go",
     '\t\tif strings.Trim(text, " ") == "" {',
     '\t\tif strings.TrimSpace(text) == "" {', ""),
    # FR-37: select picks at random when the answer and the signal are both ready, so
    # without the second check a buffered answer moves the object and the run still ends
    # with 130.
    ("M117-question-accepts-an-answer-that-raced-the-signal", "src/prompt.go",
     '\tselect {\n\tcase <-p.stop:\n\t\treturn false\n\tdefault:\n\t}\n\treturn yesnoLine(line)',
     '\treturn yesnoLine(line)', ""),
    # FR-25: mkdir applies the umask, and a strict mask creates a directory that cannot
    # be opened. Creating the basket under the umask makes the run refuse the directory
    # it just made and leave it behind, so every later run refuses it too.
    ("M118-basket-created-under-the-umask", "src/trashdir.go",
     '\t\tmkErr := mkdiratModeExact(dirFD, name, createMode)',
     '\t\tmkErr := mkdiratMode(dirFD, name, createMode)', ""),
    # The umbrella: clearing the umask for one mkdirat is only safe if it is restored.
    ("M119-mkdirat-exact-leaks-the-cleared-umask", "src/sys_linux.go",
     '\tsyscall.Umask(old)\n\treturn err',
     '\t_ = old\n\treturn err', ""),
    # FR-52/FR-53: a relative operand whose parent was removed is resolved against the
    # working directory, or the selection names nothing and a working --to is never tried.
    ("M120-restore-keeps-a-relative-path-whose-parent-is-gone", "src/restore.go",
     '\t\tcwd, cwdErr := workingDirectory()\n\t\tif cwdErr != nil {\n\t\t\treturn path\n\t\t}\n\t\treturn filepath.Join(cwd, dir, name)',
     '\t\tcwd, cwdErr := workingDirectory()\n\t\tif cwdErr != nil {\n\t\t\treturn path\n\t\t}\n\t\treturn filepath.Join(cwd, name)', ""),
    # A cleaned ".." over a path the kernel cannot resolve is how a component that has
    # become a symbolic link since names an object the typed path never denoted.
    ("M121-restore-cleans-a-dot-component-of-a-gone-path", "src/restore.go",
     '\t\tif isRootedPath(path) || hasDotComponent(dir) {',
     '\t\tif isRootedPath(path) {', ""),
    # FR-44/FR-56: encoding/json turns an undecodable byte and a lone surrogate into
    # U+FFFD, so without the check the record names an object nobody wrote and the
    # damage is never reported.
    ("M122-journal-name-accepts-undecodable-bytes", "src/indexname.go",
     '\tif strings.ContainsRune(s, utf8.RuneError) {',
     '\tif strings.ContainsRune(s, rune(-1)) {', ""),
    # FR-1: a move out of a directory that cannot be read is a rename of a known name,
    # which needs search and write on the parent, not read. Opening the parent O_RDONLY
    # refuses there where rm succeeds.
    ("M123-move-parent-opened-for-reading", "src/checks.go",
     '\tdirFD, err := openatDirSearch(atFDCWD, dirArg)',
     '\tdirFD, err := openatDir(atFDCWD, dirArg, false)', ""),
    # FR-43/AC-24: a journal that could not take the record must stop the move. The row is
    # the shape "the write failed and the move went on anyway", which the ENOSPC test sees as
    # an object in the basket with no record explaining it.
    # The same rule one level up: the record failed, the move went on. Only the ENOSPC test
    # sees this one - the journal unit test never gets as far as the rename.
    ("M126-move-goes-on-without-the-staged-record", "src/move.go",
     '\t\tstaged, err := journal.journalStaged(rec)\n\t\tif err != nil {',
     '\t\tstaged, err := journal.journalStaged(rec)\n\t\tif err != nil && false {', ""),
    ("M125-journal-write-failure-tolerated", "src/index.go",
     '\tif _, err := writeFD(j.fd, line); err != nil {\n\t\treturn fmt.Errorf("cannot write trash index: %w", err)\n\t}',
     '\tif _, err := writeFD(j.fd, line); err != nil && false {\n\t\treturn fmt.Errorf("cannot write trash index: %w", err)\n\t}', ""),
    # FR-26: the <uid> directory must be ours, or the basket of another user is read and
    # written as if it were ours. The matrix runs unprivileged, where the e2e case of stage 5c
    # skips (nobody there can own a directory), so the kill is its unit table
    # TestCheckPerUserStatBranches; without that table the row survived.
    ("M128-foreign-uid-directory-accepted", "src/trashsafety.go",
     '\tif int(st.Uid) != owner {\n\t\treturn unsafeTrashDirError(path, fmt.Sprintf("owner is uid %d", st.Uid))\n\t}\n',
     '', ""),
    # FR-13: root is never told that a file is write-protected. No filesystem here can show it
    # (root gets W_OK everywhere), so the decision is a function of two values and the table
    # kills the row.
    ("M127-root-told-a-file-is-write-protected", "src/prompt.go",
     '\tif root {\n\t\treturn false\n\t}\n', '', ""),
    # FR-57/FR-20: --init prepares the basket of the filesystem a move will use, and the
    # move resolves the path through the kernel. Cleaning the text prepares the filesystem
    # the link sits on.
    ("M124-init-resolves-the-operand-by-text", "src/init.go",
     '\t\tresolved, err := filepath.EvalSymlinks(prefix)',
     '\t\tresolved, err := filepath.Clean(prefix), error(nil)', ""),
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
# so on to `2d-m24`. Rows keep the stage-based numbering of the old plans so a report
# can still be followed from either name. These rows exist because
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
     '\t\tif !b.dirs.absent {', '\t\tif true {', ""),
    ("2e-m9-plan-ignores-taken-names", 'src/dryrun.go',
     '\t\t\tcase err == nil:\n\t\t\t\tcontinue\n',
     '\t\t\tcase false:\n\t\t\t\tcontinue\n', ""),
    # FR-38: a name this run already planned is taken, because the real run would have put
    # the earlier operand there. Without the row two operands of one invocation carry one
    # plan while the move suffixes the second (FR-31).
    ("2e-m12-plan-forgets-what-the-run-claimed", 'src/dryrun.go',
     '\t\tif b.claimed[name] {\n\t\t\tcontinue\n\t\t}\n', '', ""),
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

# Stage 3a: `--list` (FR-50, FR-51): twenty rows, one per property the mode owns, and each
# row is the property rather than a line: the plan (§5) numbered M29 for the journal read
# and left the rest of the range to the later sub-stages, so the numbering here continues
# from M29 without borrowing meanings that belong to 3b and 3c.
#
# One of these was found by the tests, not before them: the first draft printed the five
# columns of FR-50 and no mark at all, which is FR-51 unimplemented and looked green until
# TestListMarksMissingAndOrphan asked to see the mark. That is what M33 is for.
    # M29: the journal is a log, and the state of an object is its *last* record. Keeping
    # the first one instead leaves every moved object at `staged`, which is the state the
    # plan of D3-1 says no mode but --fsck may see.
    ("M29-list-counts-rows-not-objects", "src/index.go",
     '\t\t\t\tout[string(rec.ID)] = rec\n',
     '\t\t\t\tif _, seen := out[string(rec.ID)]; !seen {\n\t\t\t\t\tout[string(rec.ID)] = rec\n\t\t\t\t}\n', ""),
    # FR-51 mark 1: an object no longer in the basket is marked `missing`. The mutant keeps
    # the record's own state, so the line looks ordinary while the object is gone.
    ("M33-list-never-marks-missing", "src/list.go",
     '\t\tif rec.State != stateError {\n\t\t\titem.missing = !names[id]\n\t\t}',
     '\t\tif rec.State != stateError && false {\n\t\t\titem.missing = !names[id]\n\t\t}', ""),
    # FR-51 mark 2, and the definition of `orphan` this file documents: a settled record
    # does not account for an object. Making settled records live leaves the object
    # described by a journal that says it is somewhere else.
    ("M34-list-marks-settled-as-live", "src/list.go",
     '\t\treturn ok && (rec.State == stateStaged || rec.State == stateTrashed || rec.State == stateError)',
     '\t\treturn ok && (rec.State == stateStaged || rec.State == stateTrashed || rec.State == stateError || rec.State == stateRestored)', ""),
    # The promise the read-only mode makes: a listing of an empty filesystem must not
    # create the basket it just said was absent. Opened for writing, the mode has a
    # side effect on every path it touches.
    ("M35-list-creates-the-basket", "src/list.go",
     '\tdirs, err := openTrashDirsReadOnly(sel.root)',
     '\tdirs, err := openTrashDirs(sel.root)', ""),
    # NFR-8 through the machine-readable listing. The journal has a type for strings that
    # are bytes, and the listing prints its two paths with it; a plain Go string goes
    # through encoding/json, which substitutes U+FFFD for a byte it cannot decode. The
    # output stays valid JSON — that is why the mutant needs a name with a byte no decoder
    # can map, and why it is the `id` that hurts: it is the argument --restore takes.
    ("M36-list-json-lossy-strings", "src/listprint.go",
     '\t\t\t"id":    byteString(it.id),\n\t\t\t"src":   byteString(it.src),',
     '\t\t\t"id":    it.id,\n\t\t\t"src":   it.src,', ""),
    # `--fs` names a place, and the journal's `src` values name places resolved by the
    # kernel. Dropping the resolution leaves the mount table matched against the path as
    # typed: through a symlink onto another filesystem the listing reports the basket the
    # symlink *lives* in — empty, with exit 0 — while the records name the other one.
    # This is the shape of the L-4 bug (`--fs=/nope`) again, one step further: a wrong
    # basket that looks like an empty one.
    ("M37-list-fs-selector-not-resolved", "src/listfs.go",
     '\t\tresolved, err := resolvedFDPath(fd)\n\t\tif err != nil {',
     '\t\tresolved, err := resolvedFDPath(fd)\n\t\tresolved, err = path, error(nil)\n\t\tif err != nil {', ""),
    # The scope of a listing without operands is the working directory, and an empty scope
    # value is not neutral: an orphan's source path is empty, so swallowing the errno of
    # getcwd widens the listing to precisely the objects the scope rule keeps out. Standing
    # in a removed directory is how a user gets that errno (the reviewer's L-р5).
    ("M38-list-swallows-the-scope-errno", "src/sys_linux.go",
     '\treturn syscall.Getwd()',
     '\tworking, _ := syscall.Getwd()\n\treturn working, nil', ""),
    # D3-1: the state the journal wrote survives the FR-51 marks. Overwriting it is the
    # shape the first draft had — a record of an interrupted operation printed as `missing`,
    # which loses the one word that tells the user to run --fsck, and takes the object out
    # of --state=staged.
    ("M39-list-mark-overwrites-the-state", "src/list.go",
     '\t\tif rec.State != stateError {\n\t\t\titem.missing = !names[id]\n\t\t}',
     '\t\tif !names[id] {\n\t\t\titem.state, item.missing = stateMissing, true\n\t\t}', ""),
    # L-15: the working directory is what the kernel says, not what $PWD claims. This is
    # M37 one layer down -- M37 resolves an explicit --fs, this is the default when none was
    # given -- and it survived that fix because the two halves of one rule live in different
    # files. The mutant reproduces Go's own rule (os.Getwd takes $PWD whenever $PWD and `.`
    # stat to one object), which is exactly what a shell that walked here through a symlink
    # leaves behind. Written out instead of calling os.Getwd, because this file deliberately
    # does not import os.
    ("M40-list-scope-taken-from-pwd", "src/sys_linux.go",
     '\treturn syscall.Getwd()',
     '\tif p, ok := syscall.Getenv("PWD"); ok && p != "" {\n\t\tvar viaPWD, dot syscall.Stat_t\n'
     '\t\tif syscall.Stat(p, &viaPWD) == nil && syscall.Stat(".", &dot) == nil &&\n'
     '\t\t\tviaPWD.Dev == dot.Dev && viaPWD.Ino == dot.Ino {\n\t\t\treturn p, nil\n\t\t}\n\t}\n'
     '\treturn syscall.Getwd()', ""),
    # L-16: a source path with no directory part is damage, not a slice bound. Without the
    # guard, listing a basket whose journal was edited by hand dies with a Go panic and exit
    # 2 -- in the one command whose job is to report that damage (found in round 2).
    ("M41-list-cuts-a-source-without-a-directory", "src/list.go",
     '\ti := lastSlash(src)\n\tif i < 0 {\n\t\treturn ""\n\t}',
     '\ti := lastSlash(src)', ""),
    # D3-8: --json carries the fields of the record, not the subset the first draft found
    # useful. Six fields less still prints valid JSONL, so nothing else would notice.
    ("M42-list-json-drops-the-record-fields", "src/listprint.go",
     '\t\tif it.details {\n\t\t\trec["uid"] = it.uid',
     '\t\tif false {\n\t\t\trec["uid"] = it.uid', ""),
    # Round 3 of the 3a review found seven edits that changed how the listing answers and
    # left the whole suite green. Each row below is one of those edits, so the rule it
    # breaks — sorting, the scope, the date column, the two states L-11 exists for — is now
    # a failing test rather than a habit the code happens to keep.
    ("M43-list-unsorted-output", "src/list.go",
     '\tsort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })',
     '\tsort.Slice(items, func(i, j int) bool { return false })', ""),
    ("M44-list-scope-matched-by-prefix", "src/list.go",
     '\t\t\tif dirPartOf(it.src) != cwd {',
     '\t\t\tif !strings.HasPrefix(it.src, cwd) {', ""),
    ("M45-list-loses-the-root-directory", "src/list.go",
     '\tif i == 0 {\n\t\treturn "/"\n\t}',
     '\tif i == 100 {\n\t\treturn "/"\n\t}', ""),
    ("M46-list-human-date-column-constant", "src/listprint.go",
     '\t\tfmt.Fprintf(stdout, "%s  %s  %s  %d  %s%s\\n", it.id, it.utc, it.typ, it.size, src, mark)',
     '\t\tfmt.Fprintf(stdout, "%s  %s  %s  %d  %s%s\\n", it.id, "2000-01-01T00:00:00Z", it.typ, it.size, src, mark)', ""),
    ("M47-list-orphan-date-not-the-object", "src/list.go",
     '\t\t\titem.utc = time.Unix(st.Mtim.Sec, st.Mtim.Nsec).UTC().Format(time.RFC3339)',
     '\t\t\titem.utc = time.Time{}.Format(time.RFC3339)', ""),
    ("M48-list-error-record-marked-missing", "src/list.go",
     '\t\tif rec.State != stateError {',
     '\t\tif true {', ""),
    ("M49-list-state-error-selects-nothing", "src/list.go",
     '\tcase stateMissing:\n\t\treturn it.missing',
     '\tcase stateMissing:\n\t\treturn it.missing\n\tcase stateError:\n\t\treturn false', ""),
    # The third path of the JSON line: id and src were fixed in round 1 and the basket path
    # survived as a plain string until round 3, because every fixture kept its scratch under
    # an ASCII t.TempDir() and no test could reach the field with a byte in it.
    ("M50-list-json-lossy-basket-path", "src/listprint.go",
     '\t\t\t"trash": byteString(trashPath),',
     '\t\t\t"trash": trashPath,', ""),
    # L-20: an empty operand. The accident is `--list "$FILTER"` with the variable unset:
    # the empty string is a substring of every path, and giving an operand switches off the
    # working-directory scope, so the command answers about the whole basket. The check is in
    # checkListArgs, which both listings share: `--all-fs` has to refuse the same accident,
    # and a refusal two files have to agree on lives in one of them.
    ("M51-list-accepts-an-empty-operand", "src/listall.go",
     '\t\tif op == "" {\n\t\t\treturn fmt.Errorf("an empty operand names no object and would list the whole basket")',
     '\t\tif false && op == "" {\n\t\t\treturn fmt.Errorf("an empty operand names no object and would list the whole basket")', ""),

    ("M52-list-sorted-by-source-not-id", "src/list.go",
     'sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })',
     'sort.Slice(items, func(i, j int) bool { return items[i].src < items[j].src })', ""),
    # Stage 7 (FR-60, `--all-fs`): the enumeration and its output. Each row is a way the
    # listing could answer a question the user did not ask: name a filesystem twice, count
    # one basket as several, or let a mount point that cannot hold a basket through as one.
    ("M156-all-fs-dedupes-by-device-only", "src/listall.go",
     '\t\tkey := [2]uint64{st.Dev, st.Ino}',
     '\t\tkey := [2]uint64{st.Dev, 0}', ""),
    ("M157-all-fs-accepts-a-mounted-file-as-a-root", "src/listall.go",
     '\t\tif st.Mode&syscall.S_IFMT != syscall.S_IFDIR {',
     '\t\tif false {', ""),
    # The FR-20 fallback: the device rule answers "which filesystem is this path on", and
    # a listing that used it would name one filesystem with exit 0 and say nothing about
    # the rest — the same lie a silent fallback tells in --list today, only wider.
    ("M158-all-fs-falls-back-to-one-filesystem", "src/listall.go",
     '\t\treturn nil, false, fmt.Errorf("the mount table names no mount point")',
     '\t\treturn []string{"."}, false, nil', ""),
    ("M159-all-fs-prints-a-total-for-one-basket", "src/listprint.go",
     '\tif len(printed) > 1 {',
     '\tif len(printed) >= 0 {', ""),
    ("M160-all-fs-forgets-a-filesystem-went-unlisted", "src/listall.go",
     '\t\t\tdiagf(stderr, "warning: cannot read the basket of %s: %v", quoteName(mountPoint), err)\n\t\t\tdegraded = true',
     '\t\t\tdiagf(stderr, "warning: cannot read the basket of %s: %v", quoteName(mountPoint), err)', ""),
    ("M161-all-fs-lists-the-objects-of-the-working-directory", "src/list.go",
     '\tscoped := len(o.operands) == 0 && !o.all && !o.allFS',
     '\tscoped := len(o.operands) == 0 && !o.all', ""),
    # The exit status of a partially unreadable namespace. The pattern is the guard itself
    # and not the call inside the branch: removing the call leaves the guard to say 1 and
    # the property survives, so a row aimed there would measure the printer instead. The
    # guard stays and only its status changes — `if false` would not compile, since the
    # flag it reads would then be unused.
    ("M162-all-fs-degraded-exits-zero", "src/listall.go",
     '\tif degraded {\n\t\treturn exitFailure\n\t}',
     '\tif degraded {\n\t\treturn exitOK\n\t}', ""),

    # 3b — --restore. Every one of these is a way the mode could write somewhere the user did
    # not ask for, or say nothing when it did not write at all.
    #
    # The record of a restore keeps the path the object was trashed from (§3b, AC-20). Writing
    # where it landed instead would make the journal claim a history the object never had, and
    # a later --path selector would match a record that describes a different move.
    ("M53-restore-writes-the-destination-into-the-record", "src/restoreops.go",
     '\trec := it.rec\n\trec.UTC = ""',
     '\trec := it.rec\n\trec.Src = byteString(joinOperandPath(target.dir, name))\n\trec.UTC = ""', ""),
    # D3-17 and NFR-4: an absent basket is an answer, not a thing to build. The writable
    # entry point creates the directory and its journal.
    ("M54-restore-creates-the-basket-it-was-asked-to-read", "src/restore.go",
     '\tdirs, err := openTrashDirsReadOnly(sel.root)',
     '\tdirs, err := openTrashDirs(sel.root)', ""),
    # D3-14: a settled record is history, not an instruction. Reaching the write with one
    # means the refusal message disappears along with the refusal.
    ("M55-restore-accepts-a-settled-record", "src/restoreops.go",
     '\tcase stateRestored:\n\t\treturn errors.New("the object was already restored")',
     '\tcase stateRestored:\n\t\tif !it.present {\n\t\t\treturn errors.New("the object is not in the basket")\n\t\t}\n\t\treturn nil', ""),
    ("M56-restore-completes-a-staged-move", "src/restoreops.go",
     '\t\treturn errors.New("operation did not complete (state staged), run --fsck")',
     '\t\tif !it.present {\n\t\t\treturn errors.New("the object is not in the basket")\n\t\t}\n\t\treturn nil', ""),
    # D3-12: a relative src is damage, and the alternative was to resolve it against the
    # working directory — the object landing wherever the command happened to be typed.
    ("M57-restore-resolves-a-relative-source-against-the-cwd", "src/restoreops.go",
     '\tif !isRootedPath(src) {\n\t\tif src == "" {',
     '\tif false {\n\t\tif src == "" {', ""),
    # D3-15: restoring into the basket manufactures the orphan that --list has to report and
    # that the next --purge would offer for deletion.
    ("M58-restore-accepts-a-destination-inside-the-basket", "src/restoreops.go",
     'for _, component := range strings.Split(path, "/") {',
     'for _, component := range strings.Split("", "/") {', ""),
    # FR-52: the refusal to guess a selection. Without it a bare --restore walks the whole
    # basket, which is the one thing D-20 exists to prevent.
    ("M59-restore-treats-no-selection-as-all", "src/restore.go",
     '\tif len(o.operands) == 0 && len(o.ids) == 0 && !o.all && !o.value("--path") {',
     '\tif false {', ""),
    # D3-16: --all widens to the live records of the basket. Widening it to every record is
    # how a journal of history becomes a list of write instructions.
    ("M60-restore-all-selects-settled-records", "src/restore.go",
     '\tfor id, rec := range records {\n\t\t\tif liveRecordState(rec.State) {\n\t\t\t\tadd(id)\n\t\t\t}\n\t\t}',
     '\tfor id := range records {\n\t\t\tadd(id)\n\t\t}', ""),
    # D3-20: --path compares whole components. A prefix match would take /x/one.txt as the
    # selector for /x/one.txt.bak too, and restore an object the path did not name.
    ("M61-restore-path-selector-matched-by-prefix", "src/restore.go",
     '\treturn strings.HasPrefix(path, root+"/")',
     '\treturn strings.HasPrefix(path, root)', ""),
    # D3-17: the exit code is the union of the records' results. A run that reported success
    # after a refusal is the one output a script cannot do anything with.
    ("M62-restore-reports-success-after-a-refused-record", "src/restore.go",
     '\treturn boolExit(failed > 0)\n}\n\n// unknownIDReason',
     '\treturn boolExit(false)\n}\n\n// unknownIDReason', ""),
    # The present flag is the directory's answer. Skipping it does not create a file — the
    # kernel refuses — but it replaces "the object is not in the basket" with an errno about
    # a path, which is the message the user cannot act on.
    ("M63-restore-ignores-whether-the-object-is-there", "src/restoreops.go",
     '\tcase stateTrashed:\n\t\tif !it.present {',
     '\tcase stateTrashed:\n\t\tif false {', ""),
    # D3-13: `.` and `..` are not object names, and refusing them in the reader is what keeps
    # the write in restoreops.go from ever being handed one.
    ("M64-journal-reader-accepts-a-dot-as-an-id", "src/index.go",
     '\tif id == "" || id == "." || id == ".." {',
     '\tif id == "" {', ""),
    # FR-53 spells the free name with the counter starting at one; AC-20 names .restored-1.
    # The loop below would retry the same name forever if the counter were removed entirely,
    # so the mutant shifts the sequence rather than dropping it.
    ("M65-restore-free-name-starts-at-two", "src/restoreops.go",
     '\tfor n := 1; ; n++ {',
     '\tfor n := 2; ; n++ {', ""),
    # The two descriptors of the rename: basket is the source, the opened parent is the
    # destination. Reversing them moves the object back into the basket and reports success.
    ("M66-restore-reverses-the-rename", "src/restoreops.go",
     '\t\trerr := renameNoReplace(dirs.uidFD, id, parentFD, name)',
     '\t\trerr := renameNoReplace(parentFD, name, dirs.uidFD, id)', ""),
    # D3-17 with an unknown id: the user who named three objects gets three answers, and the
    # ones that cannot be honoured are the reason for the exit code.
    ("M67-restore-forgets-the-ids-it-could-not-find", "src/restore.go",
     '\tfor _, id := range unknown {\n\t\tdiagf(stderr, "%s", (&restoreFailure{id: id, reason: unknownIDReason(id)}).Error())\n\t\tfailed++\n\t}',
     '\tfor _, id := range unknown[:0] {\n\t\tdiagf(stderr, "%s", (&restoreFailure{id: id, reason: unknownIDReason(id)}).Error())\n\t\tfailed++\n\t}', ""),
    # D3-11: --path= and --to= are accidents with a shell variable, not selectors.
    ("M68-restore-accepts-an-empty-option-value", "src/restore.go",
     '\t\tif o.value(id) && optEmpty[id] == "" {',
     '\t\tif o.value(id) && optEmpty[id] == "never written" {', ""),
    # D3-21: a --path that matched nothing names something concrete, and silence with exit 0
    # would leave the user to find out by looking.
    ("M69-restore-is-silent-about-a-path-that-matched-nothing", "src/restore.go",
     '\tfor _, line := range unmatchedPaths {\n\t\tdiagf(stderr, "%s", line)\n\t\tfailed++\n\t}',
     '\tfor _, line := range unmatchedPaths {\n\t\tdiagf(stderr, "%s", line)\n\t}', ""),
    # FR-52 (rev.35): an id and a path operand are two kinds of name, and accepting both in
    # one line leaves each of them matched by a rule the user did not choose.
    ("M108-restore-mixes-an-id-with-a-path-operand", "src/combinations.go",
     '\tif m == modeRestore && len(o.ids) > 0 && len(o.operands) > 0 {',
     '\tif false {', ""),
    # FR-52 (rev.35): an operand is resolved against the working directory the way a move
    # resolves it (L-10). Returning the typed text makes `--restore notes.txt` name nothing.
    ("M109-restore-operand-not-resolved-against-the-cwd", "src/restore.go",
     '\tif name == "" {\n\t\treturn path\n\t}',
     '\tif true {\n\t\treturn path\n\t}', ""),
    # FR-52 (rev.35): the operand spelling takes the same list the move took. One operand is
    # not the list, and the rest of what the user named would stay in the basket silently.
    ("M110-restore-takes-only-the-first-path-operand", "src/restore.go",
     '\tfor _, op := range o.operands {\n\t\taddSelector(op, true)\n\t}',
     '\tfor i, op := range o.operands {\n\t\tif i > 0 {\n\t\t\tbreak\n\t\t}\n\t\taddSelector(op, true)\n\t}', ""),
    # AC-20's journal half: the record must actually say `restored`, or the object is back and
    # the basket still claims it — a discrepancy --list would report as `missing`.
    ("M70-restore-leaves-the-record-trashed", "src/restoreops.go",
     '\tif err := journal.journalCommitted(rec, stateRestored); err != nil {',
     '\tif err := journal.journalCommitted(rec, stateTrashed); err != nil {', ""),
    # M71-M73 exercised the removed two-snapshot refresh. AC-20 now checks that
    # path selection uses the locked snapshot in the first place.
    ("M112-restore-reads-records-before-locking", "src/restore.go",
     '\tvar lockErr error\n\tif !dirs.absent {',
     '\tvar lockErr error\n\tif !dirs.absent {\n'
     '\t\tstale, staleErr := readIndex(dirs.uidFD, stderr)\n'
     '\t\treadIndex := func(int, io.Writer) (map[string]indexRecord, error) {\n'
     '\t\t\treturn stale, staleErr\n\t\t}', ""),
    # FR-53's <N> is a count, not a decoration: the next candidate must be built from the
    # name the record carries, not from the candidate that just failed, or the third restore
    # of one basename stacks suffixes (.restored-1.restored-2) and the object lands somewhere
    # the user did not read.
    ("M74-restore-stacks-the-free-name-suffix", "src/restoreops.go",
     '\t\tnext, ok := restoredName(target.name, n)',
     '\t\tnext, ok := restoredName(name, n)', ""),

    # 3c — --purge. Every one of these is a way the mode could remove something the user did
    # not name, remove it without asking, or say it had removed something it had not. The
    # first four are the question of D3-3 and the counting rule of D3-24: a build that deleted
    # without asking would pass every test that only checks what was removed, which is why the
    # refusal on a run with no terminal is a test of its own.
    ("M75-purge-deletes-without-asking", "src/purge.go",
     '\tif !o.ignoreMissingFiles && len(deletable) > 0 {\n\t\tcode, proceed := purgeConfirm(',
     '\tif false {\n\t\tcode, proceed := purgeConfirm(', ""),
    # AC-21 rev.30: -f is the answer "yes", so it asks nothing — even where a terminal could
    # be answered. A build that asked anyway would block a script on a question nobody reads.
    ("M76-purge-asks-even-with-force", "src/purge.go",
     '\tif !o.ignoreMissingFiles && len(deletable) > 0 {\n\t\tcode, proceed := purgeConfirm(',
     '\tif true {\n\t\tcode, proceed := purgeConfirm(', ""),
    # D3-24: the question counts the record and promises bytes only for the records that have
    # bytes. Promising the size of an object that is already gone is a lie in the one line a
    # person answers, and it is the number the answer is about.
    ("M77-purge-promises-bytes-for-an-object-that-is-gone", "src/purge.go",
     '\t\tif !it.present {\n\t\t\tmissing++\n\t\t\tcontinue\n\t\t}',
     '\t\tif false {\n\t\t\tmissing++\n\t\t\tcontinue\n\t\t}', ""),
    # D3-25: a record whose object has left the basket is purged like any other, because the
    # record is what is being removed. Refusing it would make --fsck the mandatory sequel to
    # every clean-up.
    ("M78-purge-leaves-the-record-of-an-object-that-is-gone", "src/purgeops.go",
     '\tif !it.present {\n\t\t// The object is already gone',
     '\tif false {\n\t\t// The object is already gone', ""),
    # The state gate of §3c: only `trashed` is an object in the basket. Reaching the write with
    # a settled record means acting on the strength of a line that describes something else.
    ("M79-purge-accepts-a-record-that-is-not-a-trash", "src/purge.go",
     '\tcase stateRestored:\n\t\treturn errors.New("the object was already restored")',
     '\tcase stateRestored:\n\t\treturn nil', ""),
    # FR-55's selector: the age is judged against the recorded `utc`. A cutoff on the wrong
    # side of now takes the whole basket, which is the one selection nobody asked for.
    ("M80-purge-older-than-takes-every-record", "src/purge.go",
     '\t\tcutoff := now.Add(-dur)',
     '\t\tcutoff := now.Add(dur)', ""),
    # D3-26: a stamp that cannot be read is damage, and damage is reported rather than guessed
    # at. "Unreadable therefore old enough" would delete objects on a guess.
    ("M81-purge-older-than-treats-an-unreadable-stamp-as-old", "src/purge.go",
     '\t\t\t\tdamaged = append(damaged, id)\n\t\t\t\tcontinue',
     '\t\t\t\tadd(id)\n\t\t\t\tcontinue', ""),
    # The units of FR-55 are three and each is a different length of time; reading one as
    # another makes the filter mean something the user did not write.
    ("M82-purge-reads-the-hours-as-minutes", "src/purge.go",
     "\tcase 'h':\n\t\tscale = time.Hour",
     "\tcase 'h':\n\t\tscale = time.Minute", ""),
    # D3-27: treating a directory as a leaf leaves the tree behind.
    ("M83-purge-walks-a-tree-ignoring-the-type-it-read", "src/purgeops.go",
     'if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {',
     'if st.Mode&syscall.S_IFMT == syscall.S_IFREG {', ""),
    # The two primitives are not interchangeable: unlinkat with flags 0 removes a name and
    # answers EISDIR on a directory, AT_REMOVEDIR removes an empty directory. Swapping the
    # last call of the walk is the whole difference between a tree taken apart and a tree
    # reported as removed with its contents still there.
    ("M84-purge-removes-the-tree-root-with-the-wrong-flag", "src/purgeops.go",
     'if err := removeEmptyDirFD(dirFD, name); err != nil {',
     'if err := unlinkNameFD(dirFD, name); err != nil {', ""),
    # D3-17's shape, inherited from --restore: the user who named three objects gets three
    # answers, and the ones that cannot be honoured are the reason for the exit code.
    ("M85-purge-forgets-the-ids-it-could-not-find", "src/purge.go",
     '\tfor _, id := range unknown {\n\t\tdiagf(stderr, "%s", (&purgeFailure{id: id, reason: unknownBasketIDReason(id)}).Error())\n\t\tfailed++\n\t}',
     '\tfor _, id := range unknown[:0] {\n\t\tdiagf(stderr, "%s", (&purgeFailure{id: id, reason: "no such entry in the basket"}).Error())\n\t\tfailed++\n\t}', ""),
    # The exit code is the union of the records' results. A run that reported success after a
    # refusal is the one output a script cannot do anything with.
    ("M86-purge-reports-success-after-a-refused-record", "src/purge.go",
     '\t\t\tdiagf(stderr, "%s", err.Error())\n\t\t\tfailed++\n\t\t}\n\t}\n\treturn boolExit(failed > 0)\n}',
     '\t\t\tdiagf(stderr, "%s", err.Error())\n\t\t\tfailed++\n\t\t}\n\t}\n\treturn boolExit(false)\n}', ""),
    # FR-55's own sentence: a line that named no selector is a command line that did not say
    # what to do. Treating it as --all is how "purge this" becomes "purge everything".
    ("M87-purge-treats-no-selection-as-all", "src/purge.go",
     '\tif len(o.operands) == 0 && !o.all && !o.value("--older-than") {',
     '\tif false {', ""),
    # D3-11 and X-25: an empty value is a value. `--older-than=` would select everything while
    # looking like a filter, and the refusal has to say what is wrong with it.
    ("M88-purge-accepts-an-empty-older-than", "src/purge.go",
     '\t\tif o.older == "" {\n\t\t\treturn reportError(newUsageError("option \'--older-than\' requires an argument"), stderr)\n\t\t}',
     '\t\tif false {\n\t\t\treturn reportError(newUsageError("option \'--older-than\' requires an argument"), stderr)\n\t\t}', ""),
    # NFR-4 and AC-24, the property the whole sub-stage exists for: an operand names one object.
    # Widening it to the journal is the failure every other test in the mode would still pass.
    ("M89-purge-operand-selector-widened-to-the-whole-basket", "src/purge.go",
     '\tfor _, op := range o.operands {\n\t\tadd(op)\n\t}',
     '\tfor id := range records {\n\t\tadd(id)\n\t}', ""),
    # The guard's own allow-list is load-bearing: a key that names the wrong occurrence stops
    # excusing the call it was written for, and the second primitive of --purge goes with it.
    ("M90-purge-allow-list-names-the-wrong-occurrence", "src/unlinkguard_test.go",
     '\t"sys_linux.go:SYS_UNLINK#2": true,',
     '\t"sys_linux.go:SYS_UNLINK#3": true,', ""),
    # The flag word is a named constant because the rule reads an identifier, and the value is
    # what makes it AT_REMOVEDIR rather than a bit that means something else.
    ("M91-purge-names-the-removedir-flag-wrongly", "src/sys_linux.go",
     '\tatRemoveDir = 0x200',
     '\tatRemoveDir = 0x100', ""),
    # D3-28: --all names every live record, the way --restore --all does (D3-16). A build that
    # took only `trashed` would leave the user's other records out of the run in silence.
    ("M92-purge-all-skips-the-records-it-cannot-purge", "src/purge.go",
     '\t\t\tif liveRecordState(rec.State) {\n\t\t\t\tadd(id)',
     '\t\t\tif rec.State == stateTrashed {\n\t\t\t\tadd(id)', ""),
    # D3-28: the question promises what the run will do. Counting the records the state gate
    # refuses makes the one sentence a person answers a lie about the run.
    ("M93-purge-question-promises-what-the-gate-refuses", "src/purge.go",
     '\t\tif purgeableState(it) == nil {\n\t\t\tdeletable = append(deletable, it)',
     '\t\tif true {\n\t\t\tdeletable = append(deletable, it)', ""),
    # D3-29: a filter that matched nothing is not an empty basket, and saying it is contradicts
    # the line --list just printed about the object that is still there.
    ("M94-purge-empty-filter-claims-an-empty-basket", "src/purge.go",
     '\t\t\tdiagf(stderr, "nothing to purge: no entry older than %s", o.older)',
     '\t\t\tdiagf(stderr, "nothing to purge: %s holds no live entry", quoteName(dirs.uidPath))', ""),
    # D3-29 for the sibling mode: the basket may hold a file whose record is settled and
    # --list shows it, so "no live entry" is the claim the mode may make.
    ("M95-restore-empty-basket-claims-no-objects", "src/restore.go",
     'diagf(stderr, "nothing to restore: %s holds no live entry", quoteName(dirs.uidPath))',
     'diagf(stderr, "nothing to restore: %s holds no objects", quoteName(dirs.uidPath))', ""),
    # --- 3d: --fsck and --fsck --compact ---------------------------------------
    # M28 (reserved since the plan): the compaction drops the records it must keep.
    # AC-22: after the compaction the objects are restorable — a trashed record the
    # compaction removed is an object no --restore can be told about.
    ("M28-compact-drops-trashed", "src/fsckops.go",
     '\t\tcase l.rec.State == stateRestored || l.rec.State == statePurged:\n\t\t\tchanged = true',
     '\t\tcase l.rec.State == stateRestored || l.rec.State == statePurged || l.rec.State == stateTrashed:\n\t\t\tchanged = true', ""),
    # AC-22: ignoring the latest state resurrects an earlier row of a closed ID.
    ("M111-compact-keeps-history-of-settled-id", "src/fsckops.go",
     'latestState := records[id].State',
     'latestState := l.rec.State', ""),
    # M30 (reserved since the plan): a broken line ends the check, and the rest of
    # the journal is reported as clean without having been read (FR-44).
    ("M30-fsck-stops-at-malformed", "src/fsckops.go",
     '\t\t\tif err := json.Unmarshal([]byte(text), &rec); err != nil {\n\t\t\t\tdiagf(stderr, "index: skipping malformed line %d", line)\n\t\t\t\tjl.malformed++\n\t\t\t} else if !usableObjectID(rec.ID) {',
     '\t\t\tif err := json.Unmarshal([]byte(text), &rec); err != nil {\n\t\t\t\tdiagf(stderr, "index: skipping malformed line %d", line)\n\t\t\t\tjl.malformed++\n\t\t\t\treturn jl, nil\n\t\t\t} else if !usableObjectID(rec.ID) {', ""),
    # D3-31/FR-56 rev.29: the exit code is the answer a script reads. A check that
    # found damage and exited clean is the "silence that looks like success" FR-56
    # names.
    ("M96-fsck-exits-clean-over-damage", "src/fsck.go",
     '\treturn boolExit(len(findings) > 0 || jl.malformed > 0)',
     '\treturn exitOK', ""),
    # The check reports; it does not build. Opening the basket through the creating
    # entry point would make --fsck the way a filesystem grows a basket nobody moved
    # anything into (the --list rule of FR-50, inherited).
    ("M97-fsck-creates-the-basket-it-checks", "src/fsck.go",
     '\tdirs, err := openTrashDirsReadOnly(sel.root)',
     '\tdirs, err := openTrashDirs(sel.root)', ""),
    # D3-37: a record with a state this program never writes names its object, and
    # the listing must show it with that state instead of dropping it or calling the
    # object an orphan.
    ("M98-list-hides-what-only-an-unusual-record-names", "src/list.go",
     '\t\tif rec.State == stateRestored || rec.State == statePurged {\n\t\t\tcontinue\n\t\t}',
     '\t\tif !liveRecord(id) {\n\t\t\tcontinue\n\t\t}', ""),
    # D3-34: the leftover of an interrupted compaction has a name the next run finds.
    # Without the removal O_EXCL turns the next compaction into an error it could
    # have avoided, and the run refuses to clean up.
    ("M99-compact-keeps-the-leftover", "src/fsckops.go",
     '\tif err := unlinkNameFD(dirFD, compactTmpName); err != nil && err != syscall.ENOENT {',
     '\tif err := error(nil); err != nil && err != syscall.ENOENT {', ""),
    # D3-33 (review 3d): the one rewrite swaps the state token in the line's own
    # bytes. A re-encode through encoding/json escapes "&", "<", ">" and would add
    # the newline a journal without one never had: the file grows, AC-22 forbids it.
    ("M100-compact-re-encodes-the-rewritten-line", "src/fsckops.go",
     '\t\t\ttext := strings.Replace(l.text, `"state":"trashed"`, `"state":"missing"`, 1)',
     '\t\t\trec2 := l.rec\n\t\t\trec2.State = stateMissing\n\t\t\tmt, _ := json.Marshal(rec2)\n\t\t\ttext := string(mt)', ""),
    # D3-39 (review 3d): the lock is on the file, not on the name, and the
    # compaction renames the name under the lock. Without the check after the flock
    # an opener that arrived before the swap appends its record to the detached old
    # inode: the object survives, the record is lost (FR-43).
    ("M101-openIndex-locks-the-detached-journal", "src/index.go",
     '\t\terr = journalIsNamed(dirFD, fd)\n\t\tif err == nil {\n\t\t\treturn fd, nil\n\t\t}\n\t\tmoved = err',
     '\t\treturn fd, nil', ""),
    # D3-33 (review 3d): a journal whose last line had no newline keeps that
    # property; adding the missing newline grows the file by a byte (AC-22).
    ("M102-compact-adds-the-newline-the-journal-never-had", "src/fsckops.go",
     '\t\tif i < len(kept)-1 || !l.noNewline {',
     '\t\tif i >= 0 || !l.noNewline {', ""),
    # D3-33 (review 3d): the malformed lines are dropped unconditionally; a journal
    # of nothing but damage then compacts to empty instead of reporting the same
    # damage on every run forever.
    ("M103-compact-ignores-the-malformed-lines", "src/fsckops.go",
     '\tif jl.malformed > 0 {',
     '\tif jl.malformed < 0 {', ""),
    # D3-33 (review 3d): noNewline belongs to the last line of a journal that ended
    # without one; marking every parsed line would strip the newline of a journal
    # that ends with one.
    ("M104-compact-marks-every-line-as-last", "src/fsckops.go",
     '\t\t\t\tif readErr == io.EOF {',
     '\t\t\t\tif true || readErr == io.EOF {', ""),
    # 3e. M31 (reserved since the plan): the shared directory loses the sticky bit at
    # creation — FR-25's 1777 becomes 0777, and the basket every user can write into
    # becomes one where they can delete each other's objects. Killed by the mode the
    # tests read back from the kernel: the AC-12 run and the stage-1 creation test.
    ("M31-init-without-sticky", "src/trashdir.go",
     '\ttrashRootMode = 0o1777 // <fs-root>/.trash: shared, sticky',
     '\ttrashRootMode = 0o0777 // <fs-root>/.trash: shared, sticky', ""),
    # D3-41: the refusal that comes before the first syscall. Without it a non-root
    # run on a directory it owns creates a basket of the wrong owner — the state
    # FR-57 does not promise and the next run would trust.
    ("M105-init-skips-the-root-check", "src/init.go",
     '\tif os.Getuid() != 0 {',
     '\tif false && os.Getuid() != 0 {', ""),
    # D3-43: -v reports what was created. A run that reports a creation that did not
    # happen is the lie this mode exists to avoid: the second run of the idempotence
    # case prints two lines it did not create.
    ("M106-init-reports-what-it-did-not-create", "src/init.go",
     '\t\tif dirs.createdTrash {',
     '\t\tif true || dirs.createdTrash {', ""),
    # FR-57 names its operands: a --init with no path has nothing to prepare, and a
    # run that accepts it and does nothing is the accepted-and-ignored option this
    # program refuses everywhere else (FR-30, NFR-4).
    ("M107-init-without-a-path-succeeds", "src/init.go",
     '\tif len(o.operands) == 0 {',
     '\tif false {', ""),
]


def tree_hash(d):
    """The same command the gate uses, so the number in the log is the one a reviewer
    recomputes with `md5sum src/*.go | md5sum`."""
    r = subprocess.run("md5sum src/*.go | md5sum", shell=True, cwd=d,
                       capture_output=True, text=True)
    return (r.stdout or "?").split()[0]


def quarantine_fixture(before, pattern):
    """Move known mutant leftovers out of the shared root without deleting them."""
    root = '/dev/shm'
    for name in sorted(set(os.listdir(root)) - before):
        if not re.fullmatch(pattern, name):
            continue
        scratch = tempfile.mkdtemp(prefix='gate-mutant-fixture.', dir=root)
        os.rename(os.path.join(root, name), os.path.join(scratch, name))
        print('   quarantined %s/%s in %s' % (root, name, scratch), flush=True)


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
    `../LICENSE`, TestAC3RulesHaveSpecRows reads `../dev/requirements.md` — so in the
    copy they failed whatever the mutant did, and every mutant came out KILLED. A runner
    that cannot report a survivor does not measure anything; the matrix built on it says
    more about the copy than about the tests. So: the whole tree, minus what cannot be
    part of a build.
    """
    global TREE
    scratch = tempfile.mkdtemp(prefix='gate-mutants.', dir='/scratch')
    TREE = os.path.join(scratch, 'tree')
    shutil.copytree(REPO, TREE, ignore=SKIP)


def apply_mut(m):
    """Return an error string if the mutation cannot be applied safely.

    The row shapes are in `edits_of`. A pattern must occur, and it must occur once: a row that
    edits two places silently stops being the row the matrix says it is.
    """
    tgt = os.path.join(TREE, m[1])
    s = open(tgt).read()
    for pattern, replacement in edits_of(m):
        n = s.count(pattern)
        if n == 0:
            return "PATTERN-NOT-FOUND"
        if n > 1:
            return "PATTERN-NOT-UNIQUE (%d occurrences)" % n
        s = s.replace(pattern, replacement, 1)
    open(tgt, "w").write(s)
    return None


def restore(m):
    shutil.copyfile(os.path.join(REPO, m[1]), os.path.join(TREE, m[1]))


def run_tests(mut_name):
    counts = mut_name[4] or "-count=1"
    env = dict(os.environ)
    env["GOFLAGS"] = "-mod=mod"
    try:
        # errors="replace": a test that prints a file name with a byte that is not UTF-8 makes
        # the runner decode, not crash — one such row (M31, which moves the quoting of names)
        # killed a whole matrix run with UnicodeDecodeError instead of being judged.
        r = subprocess.run(["go", "test", "./src/", counts], cwd=TREE,
                           capture_output=True, text=True, errors="replace",
                           env=env, timeout=1800)
    except subprocess.TimeoutExpired:
        return "TIMEOUT", []
    out = (r.stdout or "") + (r.stderr or "")
    if r.returncode == 0:
        return "SURVIVED", []
    if "[build failed]" in out or "cannot use" in out or "declared and not used" in out or "undefined:" in out:
        return "TREE-BROKEN", []
    failed = sorted(set(re.findall(r"^--- FAIL: (Test\w+)\b", out, re.MULTILINE)))
    if not failed:
        print(out or f'go test exited {r.returncode} without output', flush=True)
        return "TEST-RUN-BROKEN", []
    return "KILLED", failed


def edits_of(m):
    """The edits of a row as a list, whichever of the two shapes the row was written in.

    A row is either (name, path, pattern, replacement, note) or, when one property is not owned
    by a single line, (name, path, [(pattern, replacement), ...], note). The second shape exists
    for the double checks of lookUpDir: removing one verdict there changes nothing, so the mutant
    that measures the property has to remove both."""
    return m[2] if isinstance(m[2], list) else [(m[2], m[3])]


def precheck(rows):
    """Report the rows whose patterns cannot be applied to the copy, without running tests.

    The two rules are exactly the ones `apply_mut` enforces — the pattern must occur, and it must
    occur once — and they are applied in the same order, to the text the earlier edits of the same
    row already produced. Counting every pattern against the untouched file would be a different
    predicate: a row whose second edit lands where the first one rewrote the text would be called
    broken here and would apply fine below. Cheap enough to run over the whole matrix on every
    invocation, which is why a partial run cannot hide a row that stopped matching."""
    dead = []
    for m in rows:
        tgt = os.path.join(TREE, m[1])
        try:
            s = open(tgt).read()
        except OSError as e:
            dead.append((m[0], "PATTERN-NOT-FOUND (%s)" % e))
            continue
        for pattern, replacement in edits_of(m):
            n = s.count(pattern)
            if n == 0:
                dead.append((m[0], "PATTERN-NOT-FOUND in %s" % m[1]))
                break
            if n > 1:
                dead.append((m[0], "PATTERN-NOT-UNIQUE (%d occurrences) in %s" % (n, m[1])))
                break
            s = s.replace(pattern, replacement, 1)
    return dead


def main():
    guard = subprocess.run(['bash', '-c', 'source "$1" && require_gate_container',
                            'mutants', os.path.join(REPO, 'scripts', 'gate-env.sh')])
    if guard.returncode != 0:
        return 1
    wanted, files, selected_by = [], [], ""
    for a in sys.argv[1:]:
        if a.startswith("--files="):
            files = [f.strip() for f in a[len("--files="):].split(",") if f.strip()]
        elif a.startswith("--selected-by="):
            selected_by = a[len("--selected-by="):]
        elif a.startswith("--"):
            print("mutants: unknown option %s (expected --files=<a.go,b.go> or "
                  "--selected-by=<how the rows were chosen>)" % a, file=sys.stderr)
            return 2
        else:
            wanted.append(a)

    # A row is selected by the file it mutates, so a change to src/restore.go runs the restore
    # rows and nothing else. A named row always outranks the filter: it is what the caller asked
    # for by hand.
    if files and not wanted:
        matrix = [m for m in MUTANTS if m[1] in files]
    else:
        matrix = [m for m in MUTANTS if not wanted or any(m[0].startswith(w) for w in wanted)]
    partial = bool(files) and not wanted
    fresh_tree()
    repo_hash = tree_hash(REPO)
    print("repo src/*.go md5: %s" % repo_hash, flush=True)
    # After the copy, not before: the hash of the copy has to be compared with the hash of the
    # repository. Printed before the copy this compares a leftover of an earlier run.
    tree = tree_hash(TREE)
    print("tree src/*.go md5: %s  %s" % (tree, "(must equal the repo hash: this is what the run mutates)"
                                          if tree == repo_hash else "*** DIFFERS FROM THE REPO ***"),
          flush=True)
    # The header of a partial run has to say so where a report reads it. A log that looks like
    # the whole matrix and is not is the failure mode this option could have become, so the line
    # is first, it names the selection, and the summary repeats it.
    if partial:
        print("matrix  : PARTIAL — %d of %d rows, whose target file is among: %s"
              % (len(matrix), len(MUTANTS), ", ".join(sorted(files))), flush=True)
        if selected_by:
            print("          selected by: %s" % selected_by, flush=True)
    else:
        print("matrix  : %d row(s)%s"
              % (len(matrix), "" if not wanted else ", named on the command line"), flush=True)
    # Differs means the copy is not this repository: either a leftover of an earlier run (what
    # fresh_tree exists to prevent) or a repository that changed between the copy and this line.
    # Either way every row below would be a statement about source the reader cannot find again.
    stale_start = tree != repo_hash
    # A row whose pattern no longer matches is a row that stopped measuring anything, and in a
    # partial run it would not even be looked at. So every row of the whole matrix is checked
    # against the tree here, cheaply, whether or not its tests run below: the alternative is a
    # mutant that quietly died because the line it edits moved, which is a green gate that means
    # less than nothing. Rows that are about to run are left out of this list, because the loop
    # below reports exactly those — a row counted in both places would be in the summary twice.
    selected = {m[0] for m in matrix}
    dead = [d for d in precheck(MUTANTS) if d[0] not in selected]
    for name, why in dead:
        print("=== %s: %s (not selected, but the row cannot be applied)" % (name, why), flush=True)

    # Not written as `killed = survived = broken = len(dead)`: that starts the count of killed at
    # the number of dead rows, so a run with one dead row reported "killed: 3 of 2" — numbers a
    # report quotes.
    killed = 0
    survived = 0
    broken = len(dead)
    survivors = []
    for m in matrix:
        err = apply_mut(m)
        if err:
            print("=== %s: %s" % (m[0], err), flush=True)
            broken += 1
            restore(m)
            continue
        # Only these two rows deliberately sabotage the cross-device fixture helpers.
        fixture = {'M13-fixture-returns-shared-root': r'\.trash',
                   'M14-fixture-leaves-its-dir': r'trash-crossdev-\d+'}.get(m[0])
        if fixture:
            subprocess.run(['findmnt', '-rn', '-M', '/dev/shm', '-t', 'tmpfs'],
                           check=True, stdout=subprocess.DEVNULL)
            before = set(os.listdir('/dev/shm'))
        status, tests = run_tests(m)
        if fixture:
            quarantine_fixture(before, fixture)
        print("=== %s: %s%s" % (m[0], status, ("" if not tests else " by %s" % tests)), flush=True)
        if status == "KILLED":
            killed += 1
        elif status == "SURVIVED":
            survived += 1
            survivors.append(m[0])
        else:
            broken += 1
        restore(m)

    print("\n--- summary ---", flush=True)
    print("killed  : %d of %d%s" % (killed, len(matrix), "   (PARTIAL run)" if partial else ""),
          flush=True)
    print("survived: %s" % (survivors or "none"), flush=True)
    print("broken  : %d" % broken, flush=True)
    if partial:
        print("note    : a partial run does not close the matrix; the full matrix on the final "
              "tree is what a report cites", flush=True)
    after = tree_hash(REPO)
    moved = after != repo_hash
    print("repo src/*.go md5 after : %s  %s" % (after,
          "(must equal the value above: the runner never writes into the repository)"
          if not moved else "*** CHANGED DURING THE RUN ***"), flush=True)

    # The exit code has to carry the verdict. This function used to return nothing, so
    # `gate.sh mutants` reported success with survivors, with a row whose pattern did not
    # apply, and with a tree that was not the one being committed. A step that is green
    # whatever happened is worse than no step at all: it is read as a check that ran.
    failures = []
    if stale_start:
        failures.append("the copy was not the repository at start (%s != %s)"
                        % (tree, repo_hash))
    if dead:
        failures.append("%d row(s) cannot be applied to this tree: %s"
                        % (len(dead), ", ".join(n for n, _ in dead)))
    if moved:
        failures.append("the repository changed while the run was going (%s != %s): these rows "
                        "describe a tree that no longer exists, so the matrix has to be "
                        "re-run on the final one" % (after, repo_hash))
    if survivors:
        failures.append("surviving mutant(s): %s" % ", ".join(survivors))
    if broken:
        failures.append("%d row(s) could not be applied" % broken)
    if not matrix:
        failures.append("no row matched, so nothing was tested")
    for line in failures:
        print("matrix failure: %s" % line, flush=True)
    if failures:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
