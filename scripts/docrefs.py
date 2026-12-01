#!/usr/bin/env python3
"""Check that documents do not cite code, files or commits that do not exist.

Why this is a script and not a habit: the project rule "a document may not cite code that
does not exist" was checked by eye for nine rounds and failed twice anyway — the handoff
cited two test names that were invented (found in the 1d review), and docs/reviews.md has
cited docsync_test.go since round 9 although no commit ever contained that file (erratum at
the end of docs/reviews.md). A rule checked by eye is checked by memory, and memory is what
produced the names.

Contract, in one line: a cited name either resolves to something the repository really has,
or it is reported. Nothing here is "probably fine".

  documents   every `*.md` in the repository root and in docs/ (a new document is covered
              without editing this file — a gate list that has to be remembered is a gate
              that lapses);
  names       backticked tokens shaped like a Go test (`TestXxx`), a repository path
              (`src/…`, `scripts/…`, `docs/…`), a commit (7-12 hex), or a specification
              identifier (`FR-`, `NFR-`, `AC-`, `X-`, `D-`, `A-`, `Q-` + digits);
  tests       a test name must be declared as `func TestXxx(` in some `*.go` under `src/`.
              The match is exact: substring matching made `TestRefusalDoesNotCreate` pass
              against `TestRefusalDoesNotCreateTheBasket`, and a truncated name is exactly
              what a rename leaves behind in a document;
  history     a test name that is not in `src/` today is a NOTE only if `func <name>` is
              declared under `src/` in some commit, and a failure otherwise. Searching the
              whole tree would let a document prove its own citation: the text that cites
              the name is itself in the tree, so an invented name committed with the document
              would be "proved" by grep. That was the first review's blocker, and the four
              names that the erratum in docs/reviews.md vouches for are exactly this case —
              they appear in no commit's src/, so the journal now says so without backticks;
  paths       `src/…`/`scripts/…`/`docs/…` must exist in the working tree and in HEAD. A file
              that lives only here and now is a citation nobody else can open; the document
              must land after the commit that adds the file, not before it;
  notes       what a note means, and only this: the citation is of something the repository
              has in its history but not in its tree today — a dated journal entry naming a
              test that a later round renamed or removed. A note is not "probably fine"; the
              final line says so in words, and there are none in this repository today;
  commits     a hex token is a commit if it is a prefix of a full hash of some commit in
              `git log --all` — not only of the abbreviated form, or a correct 8-char prefix
              of a 7-char abbreviation would fail;
  spec ids    must be defined in docs/requirements.md, at a word boundary (so `AC-1` does not
              pass because `AC-13` exists, and an identifier invented in a review report does
              not pass because the same report mentions it).

Known and deliberate blind spots — this is a tripwire with a stated reach, not a proof:
  * a name outside backticks is invisible here, and so is a name inside a fenced block, a
    glob (`TestMountedInside*`), a path with a line number (`src/x.go:251`) or a brace
    expansion (`src/sysnum_{amd6,arm64}.go`). Cite in backticks or the check does not apply;
  * Go function names that are not tests, field names, variables — not checked;
  * a name written by hand wrong (`AC-13` where `AC-12` was meant, both existing) is not a
    nonexistent code reference and cannot be caught by a tool;
  * the check reads commits: an amend erases a name, and a shallow clone has no history — so
    shallowness is detected and the run refuses to answer (exit 2) rather than printing
    "is not a commit" for citations that are fine. A silent green from a shallow checkout is
    the exact failure mode this file is about;
  * text in the working tree that was never committed is a citation of something nobody else
    has (reported as a note, see `paths` above).

Exit code: 0 clean, 1 unresolved citations, 2 the check itself could not run (no git, no
commits, unreadable document). Never 0 on a question it could not answer.

Usage:
    scripts/docrefs.py            # the whole check
    scripts/docrefs.py -v         # also list each reference as it resolves
"""

import os
import re
import subprocess
import sys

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
# Digest words that make a hex token a digest rather than a commit. Kept narrow on purpose:
# `hash` and `sum` also occur in prose ("summary", "хеш в середине фразы"), and suppression
# that is wider than the case it fixes turns the check off for the rest of the line.
DIGEST_WORD = re.compile(r"sha[-_]?[0-9]*|md5|digest|дайджест", re.I)


class CannotRun(Exception):
    pass


def git(*args):
    try:
        out = subprocess.run(["git"] + list(args), cwd=REPO, capture_output=True, text=True)
    except OSError as e:
        raise CannotRun("git could not be started: %s" % e)
    if out.returncode != 0:
        return None
    return out.stdout


def commits():
    out = git("log", "--all", "--format=%H")
    if out is None:
        raise CannotRun("`git log --all` failed: is this a git repository?")
    shas = out.split()
    if not shas:
        raise CannotRun("the repository has no commits, so history cannot be checked")
    shallow = git("rev-parse", "--is-shallow-repository")
    if shallow and shallow.strip() == "true":
        raise CannotRun("this is a shallow clone: history is not here, and a citation that "
                        "only history can vouch for would fail for the wrong reason")
    return shas


def full_hashes():
    out = git("log", "--all", "--format=%H")
    return [h for h in (out or "").split() if h]


def head_paths():
    out = git("ls-tree", "-r", "--name-only", "HEAD")
    if out is None:
        raise CannotRun("`git ls-tree HEAD` failed")
    return set(out.split())


def documents():
    found = [os.path.join(REPO, f) for f in sorted(os.listdir(REPO)) if f.endswith(".md")]
    docs_dir = os.path.join(REPO, "docs")
    if os.path.isdir(docs_dir):
        found += [os.path.join(docs_dir, f) for f in sorted(os.listdir(docs_dir))
                  if f.endswith(".md")]
    if not found:
        raise CannotRun("no Markdown documents found in %s" % REPO)
    return found


def read(path):
    try:
        return open(path, encoding="utf-8").read()
    except (OSError, UnicodeDecodeError) as e:
        raise CannotRun("cannot read %s: %s" % (path, e))


def test_names_in_tree():
    names = set()
    src = os.path.join(REPO, "src")
    if not os.path.isdir(src):
        raise CannotRun("no src/ directory in %s" % REPO)
    for dirpath, dirnames, files in os.walk(src):
        dirnames.sort()
        for f in sorted(files):
            if f.endswith(".go"):
                names.update(re.findall(r"^func (Test[A-Za-z0-9_]*)\(",
                                        read(os.path.join(dirpath, f)), re.M))
    return names


def declared_in_history(name):
    """True if `func <name>` is declared in some *.go under src/ in some commit.

    One git invocation for the whole history: the per-commit loop version cost one `git grep`
    per commit per unknown name, which is ~0.1 s per typo at today's 13 commits and grows
    with the repository — a slow gate is a gate that gets skipped.
    """
    out = git("grep", "-l", "-F", "func %s(" % name, *commits(), "--", "src/")
    if out is None:
        # git grep exits 1 with no matches, which is a normal answer; a real failure of the
        # command is reported by stderr, so do not swallow it into a silent "no".
        if git("rev-parse", "--git-dir") is None:
            raise CannotRun("git is not usable here")
        return False
    return bool(out.strip())


def main():
    args = [a for a in sys.argv[1:]]
    verbose = "-v" in args
    if [a for a in args if a != "-v"]:
        print("usage: scripts/docrefs.py [-v]", file=sys.stderr)
        return 2
    try:
        docs = documents()
        tests = test_names_in_tree()
        heads = head_paths()
        hashes = full_hashes()
        spec = read(os.path.join(REPO, "docs", "requirements.md"))
        shas = commits()
    except CannotRun as e:
        print("docrefs: CANNOT RUN — %s" % e, file=sys.stderr)
        return 2

    history_cache = {}
    ok, notes, fails, checked = 0, [], [], 0

    for path in docs:
        doc = os.path.relpath(path, REPO)
        try:
            text = read(path)
        except CannotRun as e:
            print("docrefs: CANNOT RUN — %s" % e, file=sys.stderr)
            return 2
        for lineno, line in enumerate(text.split("\n"), 1):
            for tok in (m.group(1).strip() for m in BACKTICK.finditer(line)):
                kind = next((k for k, rx in SHAPES if rx.match(tok)), None)
                if kind is None:
                    continue
                checked += 1
                verdict = None
                if kind == "test":
                    if tok in tests:
                        verdict = "ok"
                    else:
                        if tok not in history_cache:
                            history_cache[tok] = declared_in_history(tok)
                        verdict = "note" if history_cache[tok] else \
                            "FAIL `%s` is no test in src/ and no commit ever declared it " \
                            "(invented name?)" % tok
                elif kind == "path":
                    if not os.path.exists(os.path.join(REPO, tok)):
                        verdict = "FAIL `%s` does not exist in the working tree" % tok
                    elif tok not in heads:
                        verdict = "FAIL `%s` is in the working tree but not in HEAD — cite it "\
                                  "after committing the file, or it is not reproducible" % tok
                    else:
                        verdict = "ok"
                elif kind == "commit":
                    if DIGEST_WORD.search(line):
                        verdict = "ok"          # a digest, not a commit
                    elif any(h.startswith(tok) for h in hashes):
                        verdict = "ok"
                    else:
                        verdict = "FAIL `%s` is not a prefix of any commit (`git log --all` " \
                                  "knows %d)" % (tok, len(shas))
                elif kind == "specid":
                    if re.search(r"(?<![A-Za-z0-9-])%s(?![0-9])" % re.escape(tok), spec):
                        verdict = "ok"
                    else:
                        verdict = "FAIL `%s` is not defined in docs/requirements.md" % tok
                if verdict == "ok":
                    ok += 1
                    if verbose:
                        print("ok    %-22s %s" % (doc, tok))
                elif verdict.startswith("note"):
                    notes.append("%s:%d: %s" % (doc, lineno, verdict[5:].strip()))
                else:
                    fails.append("%s:%d: %s" % (doc, lineno, verdict[5:].strip()))

    print("docrefs: %d documents, %d references — %d resolved, %d note, %d FAIL "
          "(history: %d commits)" % (len(docs), checked, ok, len(notes), len(fails), len(shas)))
    for n in notes:
        print("note %s" % n)
    for f in fails:
        print("FAIL %s" % f)
    if fails:
        print("docrefs: %d unresolved citation(s)" % len(fails))
        return 1
    if notes:
        print("docrefs: every citation resolves; %d note(s) above — read them, they are "
              "citations the repository cannot vouch for by itself" % len(notes))
        return 0
    print("docrefs: every citation resolves in the tree")
    return 0


if __name__ == "__main__":
    sys.exit(main())
