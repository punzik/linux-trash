# Development notes

Developer-facing material moved out of README.md when the README became a user
document. The README keeps the purpose, the build and the usage guide; this
file keeps the stage status, the gate, the tree layout and the measurement
notes. The specification is [requirements.md](requirements.md), the
deviations table is [deviations.md](deviations.md), the stage reports and the
review log are the other files in dev/.

## Status

Stages 0–3 of §15 are complete and gated. The removal engine is from stage 1: an operand
is classified by `lstat`, checked (filesystem root, pseudo-filesystems, baskets, mounted
subtrees), and moved into `<fs-root>/.trash/<uid>/` by one
`renameat2(RENAME_NOREPLACE)` with a journal record around it. Stage 2 added the rest of
the `rm` option surface: `-f -i -I -r -R -d -v --`, `--interactive=MODE`,
`--one-file-system`, `--allow-mounted-subtrees`, `--fail-fast`, `--preserve-root[=all]`,
`--no-preserve-root`, `--dry-run`, `--help`, `--version` and the leading-hyphen hint.
Stage 3 added every basket mode: `--list`, `--restore`, `--purge`, `--fsck --compact`,
`--init`.

Stage 4 is closed: 4a (crash test AC-14), 4c (AC-24 audit), 4d (man pages, README) and
4e (the final gate, `GATE_EXIT=0` and 139/139, review PASS in round 2) are done; 4b
(root-only) is deferred to stage 5, which is the next task. See [stage4.md](stage4.md)
and [handoff.md](handoff.md).

## Build and test

```sh
go build -o trash ./src      # static binary, no dependencies, CGO not required
go test ./src/               # unit, corpus and guard tests
gofmt -l src                 # must print nothing
go vet ./src
```

The stage runs themselves — the gate, the corpus, the mutation matrix — go through
the container, so a destructive command in a run cannot reach the developer's files
(`AGENTS.md`, `dev/docker-gate.md`):

```sh
scripts/gate.sh build
bash scripts/gate.sh gate      # every step, one line per step, one verdict per check
bash scripts/gate.sh ac15      # AC-15 alone: a million-file tree, measured
bash scripts/gate.sh mutants   # the mutation matrix
```

The container has no host directory in it but this repository, mounted read-only; the
numbers it prints are container numbers and are labelled as such wherever they are
quoted. The commands above the container are the ordinary Go ones and work on any
machine with a Go toolchain.

The corpus records the behaviour of the real `rm` (`scripts/baseline.sh`); its
case count is not quoted here. Regenerating it needs
GNU `rm`, an unprivileged user and
`python3` for byte-exact names:

```sh
rm -rf testdata/rm-baseline && mkdir -p testdata/rm-baseline
scripts/baseline.sh                    # writes testdata/rm-baseline/*.json
TRASH_BASELINE_VERIFY=1 go test ./src/ -run BaselineReproducible
```

The second command re-executes `rm` for every recorded case, so a reviewer can
confirm the corpus was generated rather than hand edited.


## Test hooks in detail

Two more variables exist for the tests, not for the program:
`TRASH_BASELINE_VERIFY=1` makes the baseline test re-execute `rm` for every recorded
case, and `TRASH_AC15_FILES=<n>` asks AC-15 for a tree of that many files (the gate
step passes the number AC-15 names; without it the test skips, and `scripts/gate.sh
ac15` reads a skip as a failure).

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
  fsck.go            --fsck: the check of FR-56 and its report
  fsckops.go         the journal reader and the compaction of FR-45
  init.go            --init: the basket preparation of FR-57
  sys_linux.go       the raw syscalls, under the AC-24 guard
  sysnum_*.go        syscall numbers, one file per architecture
  *_test.go          tests, including the corpus loader and the deletion guard
scripts/baseline.sh  records the behaviour of rm
scripts/mutants.py   mutation runner: copies the tree to /tmp, mutates the copy, reports
                     which tests catch each mutant (never writes into the repository)
scripts/docrefs.py   checks that documents cite only code, paths and commits the
                     repository has
testdata/rm-baseline the recorded reference behaviour (AC-3, FR-10)
doc/trash.1         the man page, -roff; doc/trash.1.ru its Russian version
dev/requirements.md specification
dev/deviations.md   differences from rm (X-1…X-26)
dev/allowlist.md    where the code may delete files, and the guard rules
dev/docker-gate.md  the gate: design, invariants, commands
dev/stage4.md       stage 4 decisions and the AC checklist
dev/handoff.md      current state and the next task
dev/reviews.md      open review findings for the current stage
work/                local clone of coreutils, used as the behaviour reference
```

Files appear with the stage that implements them, so no empty placeholders are
carried ahead of time. Where a plan and the code disagree, the code is what is true.

## Behaviour reference

Interactive options are one table, measured against `rm` 9.11:

| option | `interactive` | `ignore_missing_files` | `prompt_once` |
| --- | --- | --- | --- |
| `-f` | never | true | false |
| `-i` | always | false | false |
| `-I` | default | false | **true** |
| `--interactive=never\|no\|none` | never | unchanged | false |
| `--interactive=once` | default | false | true |
| `--interactive=always\|yes`, `--interactive` without a value | always | false | false |

`default` is rm's `RMI_SOMETIMES`; "once" is the separate `prompt_once` field.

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


## vfat: what is and is not measured

The section 8 row for `vfat` is specification text, not a measurement
artifact: this machine's only `vfat` mount is `/boot`, and it is root-only
(`drwx------ root root`, `fmask=0077`), so a non-root run cannot create
`/boot/.trash`, and root runs are deferred to stage 5 (D4-2) -- no live vfat
move has been measured. What is established: the sticky-magic mapping behind
the warning (`TestStickyBitUnsupported`) and the warning's code path.
