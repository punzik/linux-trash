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

Stage 2 of §15 is in progress. Stage 1 landed the removal engine: an operand is
classified by `lstat`, checked (filesystem root, pseudo-filesystems, baskets,
mounted subtrees), and moved into `<fs-root>/.trash/<uid>/` by one
`renameat2(RENAME_NOREPLACE)` with a journal record around it. `-f -i -r -R -d -v
--`, `--one-file-system`, `--allow-mounted-subtrees` and `--fail-fast` work.

Options whose behaviour this build does not have yet are **refused, not ignored**:
`-I`, `--interactive`, `--preserve-root`, `--no-preserve-root`, `--dry-run` and the
basket modes answer `not implemented at this build stage` (FR-30, NFR-4). `--help`
documents all of them and names the ones that are not built yet, because an option
that is accepted and then ignored changes what the user believes the run did.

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
  main.go            entry point, mode dispatch, the TRASH_MOUNTINFO hook of §6
  cli.go             option table, combination rules, argument parsing
  version.go         --version and --help (the help text is derived from the parser)
  messages.go        diagnostics, exit codes, error kinds
  quoting.go         GNU shell-escape quoting of names (FR-10)
  hyphen.go          the `-foo` hint after a parse error (FR-7)
  checks.go          what may be moved at all: root, pseudo-fs, basket, mounts
  fstype.go          filesystem classification (FR-22)
  mountinfo.go       the mount table: filesystem root (FR-20), mounted subtrees (FR-29)
  naming.go          entry names inside the basket (FR-31)
  move.go            the move: checks, name choice, renameat2(RENAME_NOREPLACE)
  prompt.go          the questions of -i and -I (FR-12, FR-13)
  refusal.go         which errno means what, per call site (FR-8, X-13)
  trashdir.go        the trash directory and its safety checks (FR-25..FR-28)
  index.go           the metadata journal (FR-40..FR-44)
  sys_linux.go       the raw syscalls, under the AC-24 guard
  sysnum_*.go        syscall numbers, one file per architecture
  *_test.go          tests, including the corpus loader and the deletion guard
scripts/baseline.sh  records the behaviour of rm
scripts/mutants.py   mutation runner: copies the tree to /tmp, mutates the copy, reports
                     which tests catch each mutant (never writes into the repository)
scripts/docrefs.py   checks that documents cite only code, paths and commits the
                     repository has
testdata/rm-baseline the recorded reference behaviour (AC-3, FR-10)
docs/requirements.md specification
docs/stage2.md       stage 2 breakdown, measurements, substage reports
work/                local clone of coreutils, used as the behaviour reference
```

Files appear with the stage that implements them (list.go, restore.go, purge.go,
fsck.go and init.go are still to come), so no empty placeholders are carried ahead of
time. Where a plan and the code disagree, the code is what is true: `docs/stage2.md`
describes the tree as it is and marks the rest as a plan.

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
but has no effect, quoting always uses C-locale byte semantics, and long options
are not abbreviated — `trash` wants the whole name, while `rm` takes any unambiguous
prefix (`--recur`, `--verbos`), a rule that cannot hold once the extension options
are there. The same applies to option values: `--interactive=a` is refused here, where
`rm` reads it as `always` (X-25).

## License

GPL-3.0-or-later, see [LICENSE](LICENSE). `--version` prints the notice; the
correspondence between the two is a test, not a hope.
