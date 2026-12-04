#!/usr/bin/env bash
#
# scripts/dupecomments.sh — catch a comment block that got pasted twice.
#
# Why this exists: while writing --list, one edit left the doc comment of a function in
# the file twice, wording for wording. gofmt, vet and the tests are silent about it, and
# the next reader has no way to tell whether the repetition means two rules or one
# accident. The same class of slip is cheap to detect and expensive to notice by reading,
# so the gate reads it instead.
#
# The check is deliberately dumb: any window of three consecutive comment lines that
# appears at two places in the same file is reported. Three lines is long enough that
# honest repetition (a heading, a short refrain like "// Returns:") does not trip it, and
# short enough that a pasted paragraph is caught even when only part of it was copied.
#
# A report is a failure: exit 1. A file with no comment windows at all is a pass, not a
# broken check — the absence of repetition is the normal state, unlike a syntax check
# that would be fooled by never parsing anything.

set -o errexit -o nounset -o pipefail

# The scan is rooted at src relative to the repository, so the script can be run from
# anywhere; the gate invokes it with no arguments.
cd "$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"

python3 - src <<'PY'
import glob, sys

root = sys.argv[1]
found = 0
for path in sorted(glob.glob(root + "/*.go")):
    with open(path, encoding="utf-8") as handle:
        lines = handle.read().split("\n")
    # Index every 3-line comment window, then report the ones seen twice. O(n^2) on
    # purpose: the files are a few hundred lines, and a hash map would let the first
    # match hide the second place we need printed.
    for i in range(len(lines) - 2):
        window = tuple(lines[i:i + 3])
        if not all(line.startswith("//") for line in window):
            continue
        for j in range(i + 3, len(lines) - 2):
            if tuple(lines[j:j + 3]) == window:
                print(f"{path}: lines {i + 1} and {j + 1} carry the same comment:")
                for line in window:
                    print("    " + line[:100])
                found += 1
if found:
    print(f"dupecomments: {found} repeated comment window(s); a pasted paragraph is a bug")
    sys.exit(1)
print("dupecomments: no repeated comment window in src/*.go")
PY
