#!/usr/bin/env python3
"""Check that documents do not cite code, files or commits that do not exist.

Why this is a script and not a habit: the project rule "a document may not cite code that
does not exist" was checked by eye for nine rounds and failed twice anyway — the handoff
cited two test names that were invented (found in the 1d review), and docs/reviews.md has
cited docsync_test.go since round 9 although no commit ever contained that file (erratum at
the end of docs/reviews.md). A rule checked by eye is checked by memory, and memory is what
produced the names.

Contract, in one line: a cited name either resolves to something the repository has, or it
is reported. Nothing here is "probably fine".

  documents   every `*.md` in the repository root and under docs/ (recursive). A new
              document is covered without editing this file: a gate list that must be
              remembered is a gate that lapses;
  names       backticked tokens shaped like a Go test (`TestXxx`), a repository path
              (`src/…`, `scripts/…`, `docs/…`), a commit (7-12 hex), or a specification
              identifier (`FR-`, `NFR-`, `AC-`, `X-`, `D-`, `A-`, `Q-` + digits). Text
              outside backticks is not a citation and is not read;
  tests       must be declared as `func TestXxx(` in a `*.go` under `src/`. The match is
              exact — substring matching let `TestRefusalDoesNotCreate` pass against
              `TestRefusalDoesNotCreateTheBasket`, and a truncated name is exactly what a
              rename leaves in a document;
  paths       must exist in the working tree. A name that exists here but is not in HEAD
              gets a note, which is the normal state while a change is still uncommitted;
              a path that is not in the tree at all fails — cite a retired file in prose,
              without backticks;
  commits     a hex token must be a prefix of a full hash known to `git log --all`. The
              abbreviation is not enough: a document may use 8 characters of a commit whose
              abbreviation is 7. There is no exception: a golden digest value quoted in prose
              is written without backticks, because "a line that mentions a digest" is exactly
              the rule that let a fabricated commit hash survive two rounds of review of this
              file — first through `hash` and `sum` in prose, then through `sha` inside
              `unshare`. Data is not cited in backticks;
  spec ids    must be defined in docs/requirements.md, at a word boundary — so `AC-1` does
              not pass because `AC-13` exists, and an identifier invented in a review report
              does not pass because that report mentions it;
  history     a test name that is not in `src/` today is a NOTE only if `func <name>(` is
              declared under `src/` in some commit, and a failure otherwise. Proving it by
              searching the whole tree would let a document vouch for its own citation — the
              text citing the name is itself in the tree — and that was the first review's
              blocker: the five names the erratum vouched for are declared in no commit's
              src/, so the journal now writes them without backticks and stops vouching;
  notes       mean exactly this, and nothing else: the citation rests on something the
              repository cannot show in its tree today (a test that history declares but the
              tree no longer has, or a file present here and not yet committed). Notes are
              printed with the name and the line, the closing line counts them, and exit
              stays 0 — a dated journal entry may legitimately cite yesterday's code.

Reach, stated because a tripwire that overstates itself is worse than a narrow one:
  * a name outside backticks is invisible, and so are globs (`TestMountedInside*`,
    `src/*.go`), paths with line numbers (`src/x.go:251`), brace expansions
    (`src/sysnum_{amd6,arm64}.go`) and anything over 90 characters. Taking a name out of
    backticks is precisely how a citation escapes this check: it also escapes the reader's
    eye, so do it only when the thing no longer exists, and say so (that is what the
    erratum does). A backticked name inside a fenced block is still checked;
  * only tests are checked among Go identifiers: function names that are not tests, fields,
    variables — not read;
  * `a wrong citation of an existing thing` (AC-12 where AC-13 was meant) is not this
    tool's problem;
  * history is text: a committed comment containing `func TestFoo(t *testing.T)` buys a note
    (the blocker of round 1 — the document proving itself — is closed; a fully parsed proof
    is not worth a Go parser in a docs gate);
  * a shallow clone has no history and refuses to run (exit 2), as does a git too old to say
    whether the clone is shallow — the history check is what separates a retired name from an
    invented one, so guessing would decide the gate;
  * `git commit --amend` erases a name from history: a citation of something that existed only
    in an amended-away commit becomes a FAIL that accuses the document of inventing it. That is
    the right outcome (the name is not in this repository's history) but the wrong accusation,
    and nothing here can tell the two apart;
  * a file referenced by bare basename — `main.go`, `cli_test.go` — is not a path to this tool.
    Many citations in these documents are written that way, and renaming a file is invisible to
    the check until the document spells the directory; cite `src/main.go` when you mean it.
    The shape is deliberately not widened to bare `*.go`: the documents also use bare names for
    things that do not exist (`x_test.go`, an invented example) and for files a later stage will
    add (`purge.go`), and a check that reddens on fiction trains its author to drop backticks,
    which is the one input this tool cannot see;
  * a test declaration is text, not a parsed declaration. Today's tree says the same thing as
    `go test -list '.*'` — 238 names both ways, checked in review — but the mechanism is a
    pattern: in the working tree it is `func TestXxx(` at the start of a line, so a line inside
    a raw-string fixture that only imitates a declaration counts as one; in history it is the
    looser substring `func TestXxx(` anywhere in a line, so a name that survives only inside a
    comment in some commit buys a note. `go test -list` would be exact and would put a toolchain
    dependency into a docs gate; if this ever bites, that is the fix, not a second matcher.
  * a bare name written without backticks is prose by definition. The journal uses that for
    names that never existed; it also leaves 14 real citations to existing tests unchecked, and
    nothing distinguishes "explained in the erratum" from "forgotten".

Exit code: 0 clean (notes allowed, and they are printed), 1 unresolved citations, 2 the
check could not run (no git, no commits, shallow repository, unreadable document), 64 wrong
invocation. A question it cannot answer never exits 0.

Usage:
    scripts/docrefs.py            # the whole check
    scripts/docrefs.py -v         # also list each reference as it resolves
"""

import os
import re
import signal
import subprocess
import sys

# `docrefs.py | head` must not end in a Python traceback about a closed stdout. Where the
# platform has no SIGPIPE, nothing to do: the pipe error is then an ordinary write failure.
if hasattr(signal, "SIGPIPE"):
    signal.signal(signal.SIGPIPE, signal.SIG_DFL)

REPO = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))

BACKTICK = re.compile(r"`([^`\n]{2,90})`")
SHAPES = [
    ("test", re.compile(r"^Test[A-Z][A-Za-z0-9_]*$")),
    ("path", re.compile(r"^(src|scripts|docs)/[A-Za-z0-9_.-]+(?:\.[A-Za-z0-9]+)?$")),
    # A commit reference in these documents is 7-12 hex chars; longer runs of hex are content
    # hashes (the md5 of src/*.go is 32 chars), which are data, not commits.
    ("commit", re.compile(r"^[0-9a-f]{7,12}$")),
    ("specid", re.compile(r"^(?:FR|NFR|AC|X|D|A|Q)-\d+$")),
]
TEST_DECL = re.compile(r"^func (Test[A-Za-z0-9_]*)\(", re.M)


class CannotRun(Exception):
    pass


def git(*args, nomatch=False):
    """stdout of a git command.

    `nomatch=True` is for the greps, where exit 1 is an answer ("no matches") and only exit
    >= 2 is a failure. Without that distinction a `git grep` that dies — a corrupt object, a
    concurrent `git gc`, an OOM — looks like "this name is nowhere", which for HEAD means
    "every test in the tree is uncommitted", which is reported as 211 notes, which exits 0.
    A check that cannot answer must not exit 0, and that was the third round's major.
    """
    try:
        out = subprocess.run(["git"] + list(args), cwd=REPO, capture_output=True, text=True)
    except OSError as e:
        raise CannotRun("git could not be started: %s" % e)
    if out.returncode == 0:
        return out.stdout
    if nomatch and out.returncode == 1:
        return ""
    raise CannotRun("git %s failed (exit %d): %s"
                    % (" ".join(args[:3]), out.returncode, out.stderr.strip()[:200]))


def commits():
    shas = git("log", "--all", "--format=%H").split()
    if not shas:
        raise CannotRun("the repository has no commits, so history cannot be checked")
    return shas


def shallow_state():
    """"false" or nothing. Anything else — shallow, or a git too old to answer — refuses:
    history is how a retired name is distinguished from an invented one, and guessing
    "probably not shallow" would let the guess decide the gate."""
    value = git("rev-parse", "--is-shallow-repository").strip()
    if value == "true":
        raise CannotRun("this is a shallow clone: history is not here, and a citation that "
                        "only history can vouch for would fail for the wrong reason")
    if value != "false":
        raise CannotRun("`git rev-parse --is-shallow-repository` answered %r; the history check "
                        "needs to know" % value)
    return value


def head_paths():
    return set(git("ls-tree", "-r", "--name-only", "HEAD").split())


def head_tests():
    """Test names declared under src/ in HEAD — one git call, parsed here."""
    out = git("grep", "-h", "-E", r"^func Test[A-Za-z0-9_]*\(", "HEAD", "--", "src/",
              nomatch=True)
    return {m.group(1) for m in re.finditer(r"^func (Test[A-Za-z0-9_]*)\(", out, re.M)}


def documents():
    found = [os.path.join(REPO, f) for f in sorted(os.listdir(REPO)) if f.endswith(".md")]
    docs_dir = os.path.join(REPO, "docs")
    for dirpath, dirnames, files in os.walk(docs_dir):
        dirnames.sort()
        found += [os.path.join(dirpath, f) for f in sorted(files) if f.endswith(".md")]
    if not found:
        raise CannotRun("no Markdown documents found in %s" % REPO)
    return found


def read(path):
    try:
        return open(path, encoding="utf-8").read()
    except (OSError, UnicodeDecodeError) as e:
        raise CannotRun("cannot read %s: %s" % (path, e))


def worktree_tests():
    names = set()
    src = os.path.join(REPO, "src")
    if not os.path.isdir(src):
        raise CannotRun("no src/ directory in %s" % REPO)
    for dirpath, dirnames, files in os.walk(src):
        dirnames.sort()
        for f in sorted(files):
            if f.endswith(".go"):
                names.update(TEST_DECL.findall(read(os.path.join(dirpath, f))))
    return names


def declared_in_history(name, shas):
    """True if `func <name>(` is declared under src/ in some commit.

    One git invocation for the whole history: the per-commit loop cost one `git grep` per
    commit per unknown name — ~0.1 s per typo at 13 commits, ~2 s at 213, and a slow gate is
    a gate that gets skipped.
    """
    out = git("grep", "-l", "-F", "func %s(" % name, *shas, "--", "src/", nomatch=True)
    return bool(out.strip())


def main():
    args = sys.argv[1:]
    verbose = "-v" in args
    if "-h" in args or "--help" in args:
        print(__doc__)
        return 0
    if [a for a in args if a not in ("-v", "-h", "--help")]:
        # exit 2 is reserved for "the check could not run", so a wrong invocation must not
        # borrow it: a caller that reads 2 as "docrefs broke" would be lied to.
        print("usage: scripts/docrefs.py [-v]", file=sys.stderr)
        return 64
    try:
        docs = documents()
        wt_tests = worktree_tests()
        h_tests = head_tests()
        heads = head_paths()
        shas = commits()
        shallow = shallow_state()
        spec = read(os.path.join(REPO, "docs", "requirements.md"))
    except CannotRun as e:
        print("docrefs: CANNOT RUN — %s" % e, file=sys.stderr)
        return 2

    history_cache = {}
    ok, notes, fails, checked = 0, [], [], 0
    try:
        for path in docs:
            doc = os.path.relpath(path, REPO)
            for lineno, line in enumerate(read(path).split("\n"), 1):
                for tok in (m.group(1).strip() for m in BACKTICK.finditer(line)):
                    kind = next((k for k, rx in SHAPES if rx.match(tok)), None)
                    if kind is None:
                        continue
                    checked += 1
                    where = "%s:%d" % (doc, lineno)
                    verdict = ""

                    if kind == "test":
                        if tok in wt_tests:
                            verdict = ("ok" if tok in h_tests else
                                       "note `%s` is declared in the working tree but not in "
                                       "HEAD — normal before the commit that adds it" % tok)
                        else:
                            if tok not in history_cache:
                                history_cache[tok] = declared_in_history(tok, shas)
                            verdict = ("note `%s` is in no test in src/ today; a commit "
                                       "declares it — a dated journal entry may still be true"
                                       % tok) if history_cache[tok] else \
                                ("FAIL `%s` is declared by no test in src/ and by no commit "
                                 "ever — invented name?" % tok)
                    elif kind == "path":
                        if not os.path.exists(os.path.join(REPO, tok)):
                            verdict = ("FAIL `%s` is not in the working tree — cite a retired "
                                       "path in prose, without backticks" % tok)
                        elif tok not in heads:
                            verdict = ("note `%s` is in the working tree but not in HEAD — "
                                       "normal before the commit that adds it" % tok)
                        else:
                            verdict = "ok"
                    elif kind == "commit":
                        if any(h.startswith(tok) for h in shas):
                            verdict = "ok"
                        else:
                            verdict = ("FAIL `%s` is not a prefix of any commit "
                                       "(`git log --all` knows %d)" % (tok, len(shas)))
                    else:  # specid
                        if re.search(r"(?<![A-Za-z0-9-])%s(?![0-9])" % re.escape(tok), spec):
                            verdict = "ok"
                        else:
                            verdict = ("FAIL `%s` is not defined in docs/requirements.md"
                                       % tok)

                    if verdict == "ok":
                        ok += 1
                        if verbose:
                            print("ok    %-22s %s" % (doc, tok))
                    elif verdict.startswith("note"):
                        notes.append("%s: %s" % (where, verdict[5:].strip()))
                    else:
                        fails.append("%s: %s" % (where, verdict[5:].strip()))
    except CannotRun as e:
        print("docrefs: CANNOT RUN — %s" % e, file=sys.stderr)
        return 2

    print("docrefs: %d documents, %d references — %d resolved, %d note, %d FAIL "
          "(history: %d commits, shallow: %s)"
          % (len(docs), checked, ok, len(notes), len(fails), len(shas), shallow))
    for n in notes:
        print("note %s" % n)
    for f in fails:
        print("FAIL %s" % f)
    if fails:
        print("docrefs: %d citation(s) the repository cannot support" % len(fails))
        return 1
    if notes:
        print("docrefs: every citation resolves in the tree; %d note(s) above rest on history "
              "or on an uncommitted file — read them" % len(notes))
    else:
        print("docrefs: every citation resolves in the tree")
    return 0


if __name__ == "__main__":
    sys.exit(main())
