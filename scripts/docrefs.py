#!/usr/bin/env python3
"""Check that documents do not cite code, files or commits that do not exist.

Why this is a script and not a habit: the project rule "a document may not cite code that
does not exist" was checked by eye for nine rounds and failed twice anyway — the handoff
cited two test names that were invented (found in the 1d review), and docs/reviews.md has
cited `src/docsync_test.go` since round 9 although no commit ever contained that file
(erratum at the end of docs/reviews.md). A rule that is checked by eye is checked by
memory, and memory is what produced the names.

What it reads: every document listed in DOCS below. What it checks: each backticked token
that *looks like* a Go test function, a repository path, a script, a git hash or an X-/FR-/
AC-/NFR-/D- identifier.

Deliberate limits (this is a tripwire, not a proof):
  * only the shapes in IDENT are considered; prose is not parsed. A name written without
    backticks is invisible here — that is why the journal entries cite names in backticks;
  * historical entries are history: a name that existed at the time of a round and left the
    tree later is a true statement about that date, so it is reported as `note`, not as a
    failure. A name that no commit ever contained is a hard error — that is the class of
    defect that actually misleads, and it is what the eye missed twice;
  * a hash is checked against `git log --all`, so a hash from a rewritten history fails.

Usage:
    scripts/docrefs.py            # exit 1 if anything is unresolved
    scripts/docrefs.py -v         # also list what was checked
"""

import os
import re
import subprocess
import sys

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DOCS = ["AGENTS.md", "README.md", "docs/requirements.md", "docs/stage1.md",
        "docs/reviews.md", "docs/handoff.md", "docs/allowlist.md"]

BACKTICK = re.compile(r"`([^`\n]{2,80})`")

# A hex token of 7-12 chars is read as a commit reference only when the line is not about
# digests: `TestNameDigestGoldenValues` cites sha256 prefixes of `abc`, `x`, `` and so on,
# and those are data. Without this the tripwire cries wolf, and a wolf that cries in every
# run is not read.
DIGEST_LINE = re.compile(r"sha|md5|digest|дайджест|hash|хеш|sum", re.I)
IDENT = [
    ("test", re.compile(r"^Test[A-Z][A-Za-z0-9_]*$")),
    ("src", re.compile(r"^src/[A-Za-z0-9_]+\.go$")),
    ("script", re.compile(r"^scripts/[A-Za-z0-9_.]+$")),
    ("docs", re.compile(r"^docs/[A-Za-z0-9_.-]+$")),
    # A commit reference in these documents is 7-12 hex chars. Longer runs of hex are
    # content hashes (the md5 of src/*.go is 32 chars), which are data, not a commit.
    ("hash", re.compile(r"^[0-9a-f]{7,12}$")),
    ("ref", re.compile(r"^(X|FR|NFR|AC|D|A|Q)-\d+[a-z]?$")),
]

def sources():
    src = os.path.join(REPO, "src")
    return "\n".join(open(os.path.join(src, f), encoding="utf-8").read()
                     for f in sorted(os.listdir(src)) if f.endswith(".go"))


def commits():
    return subprocess.run(["git", "log", "--all", "--format=%H"], cwd=REPO,
                          capture_output=True, text=True).stdout.split()


def all_trees_contain(needle, is_path=True):
    """True if `needle` appears in any commit: as a path, or as text (`func TestFoo`).

    This is what separates a real history from an invented name: a file or a test that was
    renamed away is a true statement about the date it was written, a name that no commit
    ever contained is a defect that misleads the next reader."""
    for sha in commits():
        if is_path:
            files = subprocess.run(["git", "ls-tree", "-r", "--name-only", sha], cwd=REPO,
                                   capture_output=True, text=True).stdout.split()
            if needle in files:
                return True
        else:
            hit = subprocess.run(["git", "grep", "-l", "-F", needle, sha], cwd=REPO,
                                 capture_output=True, text=True)
            if hit.returncode == 0 and hit.stdout.strip():
                return True
    return False


def known_hashes():
    out = subprocess.run(["git", "log", "--all", "--format=%h %H"], cwd=REPO,
                         capture_output=True, text=True).stdout
    return {line.split()[0] for line in out.splitlines()}


def main():
    verbose = "-v" in sys.argv
    src = sources()
    spec = "".join(open(os.path.join(REPO, p), encoding="utf-8").read()
                   for p in ("docs/requirements.md", "docs/stage1.md", "docs/reviews.md",
                             "docs/allowlist.md"))
    hashes = known_hashes()
    cache_memo = {}

    def cache(key):
        if key not in cache_memo:
            kind, name = key
            cache_memo[key] = all_trees_contain(name, is_path=(kind == "path"))
        return cache_memo[key]

    problems, notes, checked = [], [], 0

    for doc in DOCS:
        path = os.path.join(REPO, doc)
        if not os.path.exists(path):
            problems.append("%s: the document itself is missing" % doc)
            continue
        text = open(path, encoding="utf-8").read()
        lines = text.split("\n")
        tok_lines = {}
        for ln, line in enumerate(lines):
            for m in BACKTICK.finditer(line):
                tok_lines.setdefault(m.group(1).strip(), ln)
        for tok in tok_lines:
            kind = next((k for k, rx in IDENT if rx.match(tok)), None)
            if kind is None:
                continue
            checked += 1
            if kind == "test":
                if ("func " + tok) not in src:
                    if not cache(("text", tok)):
                        problems.append("%s: `%s` is not a test in src/ and never was one "
                                        "in any commit — invented name" % (doc, tok))
                    else:
                        notes.append("%s: `%s` left the tree (renamed or removed): a dated "
                                     "journal entry may still be true" % (doc, tok))
            elif kind in ("src", "script", "docs"):
                if not os.path.exists(os.path.join(REPO, tok)):
                    if cache(("path", tok)):
                        notes.append("%s: `%s` existed in history but not in the tree — the "
                                     "sentence must say so" % (doc, tok))
                    else:
                        problems.append("%s: `%s` never existed in any commit" % (doc, tok))
            elif kind == "hash":
                if DIGEST_LINE.search(lines[tok_lines[tok]]):
                    continue
                if tok not in hashes and not any(h.startswith(tok) for h in hashes):
                    problems.append("%s: `%s` is not a commit in this repository" % (doc, tok))
            elif kind == "ref":
                if tok not in spec:
                    problems.append("%s: `%s` is not defined in the specification" % (doc, tok))
            if verbose:
                print("ok  %-22s %s" % (doc, tok))

    print("docrefs: %d documents, %d references checked" % (len(DOCS), checked))
    for n in notes:
        print("note %s" % n)
    for p in problems:
        print("FAIL %s" % p)
    if problems:
        print("docrefs: %d unresolved reference(s)" % len(problems))
        return 1
    print("docrefs: every cited name resolves")
    return 0


if __name__ == "__main__":
    sys.exit(main())
