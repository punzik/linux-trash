# trash — `rm`, but the files go to `.trash`

`trash` accepts the same options and operands as GNU `rm` and returns the same
exit codes, but instead of `unlink` it `rename`s each operand into
`<fs-root>/.trash/<uid>/YYMMDDHHMMSS-<name>` and records the original path in
`<fs-root>/.trash/<uid>/index.jsonl`. Nothing is ever deleted except by
`--purge` / `--fsck --compact`.

AC-24 has two halves: the static deletion guard (`src/unlinkguard_test.go`, landed
here) and the integration half that proves no error path can lose a file, which is
gated at stage 4.

The specification is [docs/requirements.md](docs/requirements.md) (status
Approved): requirements `FR-*`, non-functional `NFR-*`, acceptance criteria
`AC-*`, deviations from `rm` in §11.

## Status

Stage 0 of §15 is done: project skeleton, the `rm` behaviour corpus and its
harness, name quoting (FR-10) and the option combination rules (FR-2a..FR-2c).

**The binary deliberately refuses to move anything yet.** No operation mode is
registered, so every operand is reported as `not implemented at stage 0` and
nothing on disk is touched (FR-30, NFR-4). Stage 1 lands the removal engine.

Development stages are gated by an independent subagent review, see
[AGENTS.md](AGENTS.md); results are recorded in `docs/reviews.md`.

## Build and test

```sh
go build -o trash ./src      # static binary, no dependencies, CGO not required
go test ./src/               # unit, corpus and guard tests
gofmt -l src                 # must print nothing
go vet ./src
```

The corpus records the behaviour of the real `rm` (`scripts/baseline.sh`); its
case count grows with the stages, so it is not quoted here. Regenerating it needs
GNU `rm`, an unprivileged user and
`python3` for byte-exact names:

```sh
rm -rf testdata/rm-baseline && mkdir -p testdata/rm-baseline
scripts/baseline.sh                    # writes testdata/rm-baseline/*.json
TRASH_BASELINE_VERIFY=1 go test ./src/ -run BaselineReproducible
```

The second command re-executes `rm` for every recorded case, so a reviewer can
confirm the corpus was generated rather than hand edited.

## Environment

Three variables exist, all of them off by default: an unset variable changes
nothing at all, and a malformed value is an error rather than a silent fallback.

| Variable | Meaning | Default |
| --- | --- | --- |
| `TRASH_MOUNTINFO` | read the mount table from this file instead of `/proc/self/mountinfo` (FR-20, FR-29) | unset |
| `TRASH_DIRNAME` | the per-filesystem trash directory name (FR-25) | unset, i.e. `.trash` |
| `TRASH_FORCE_UID` | use `<root>/.trash/<uid>` of this uid (FR-25) | unset, i.e. `getuid()` |

`TRASH_FORCE_UID` selects the *name of the subdirectory only*. The directory is
created by and owned by the real uid, and the ownership checks of FR-26 compare
against the real uid, so for an unprivileged run this cannot reach another user's
basket: their directory is owned by them, the check refuses it, and the kernel would
refuse the `openat` of a `0700` directory anyway. It exists so that tests can
exercise the per-user layout without changing the process identity. Running the
program as root with a forced uid defeats the check — as root does generally — so
the variable is a test hook, not a feature.

## Layout

```
src/                 package main, flat by design (NFR-9)
  main.go            entry point and mode dispatch
  cli.go             option table, combination rules, stage 0 argument parsing
  messages.go        diagnostics, exit codes, error kinds
  quoting.go         GNU shell-escape quoting of names (FR-10)
  version.go         --version, minimal --help
  trashdir.go        trash directory name and modes (FR-25)
  index.go           metadata record schema (FR-41)
  *_test.go          tests, including the corpus loader and the deletion guard
scripts/baseline.sh  records the behaviour of rm
scripts/mutants.py   mutation runner: copies the tree to /tmp, mutates the copy, reports
                     which tests catch each mutant (never writes into the repository)
testdata/rm-baseline the recorded reference behaviour (AC-3, FR-10)
docs/requirements.md specification
work/                local clone of coreutils, used as the behaviour reference
```

Further files appear with the stage that implements them (fsroot.go, naming.go,
move.go, list.go, restore.go, purge.go, fsck.go, init.go), so no empty
placeholders are carried ahead of time.

## Behaviour reference

The basket directory `<filesystem-root>/.trash` is `1777` by requirement
(FR-25: several users share one basket per filesystem, each with a private
`<uid>/` directory inside). The mode is set explicitly on every run, so a
basket narrowed by hand — `chmod 700 .trash` — is widened back to `1777` the
next time `trash` touches that filesystem. Privacy does not live in that mode:
it is `<uid>/` at `0700`, owned by the uid, and the ownership checks (FR-26)
refuse a directory that is not yours.


`work/coreutils` is a git-ignored clone of GNU coreutils used as the authority
for `rm`'s exact behaviour. The clone used for the specification is

```
git clone https://github.com/coreutils/coreutils work/coreutils
# HEAD used for the specification: f73b4c9e7202a5af082e2a44729db04df3e803b9
```

Key files, in the clone (that clone is git-ignored, so these paths exist only where someone
ran the command above): `work/coreutils/src/rm.c` (options, prompts, exit codes),
`work/coreutils/src/remove.c` (the actual removal logic, `-i`/`-I` semantics, error
suppression) and `work/coreutils/gl/lib/root-dev-ino.h` (the `--preserve-root` failsafe).

## Known deviations from `rm`

See §11 of the specification. The short version: `trash` renames instead of
deleting, so `-v` prints one line per operand, `--one-file-system` refuses the
operand instead of skipping part of a tree, a subtree containing a mount point
is refused unless `--allow-mounted-subtrees`, `--no-preserve-root` is accepted
but has no effect, and quoting always uses C-locale byte semantics.
