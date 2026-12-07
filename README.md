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

Stage 3 of §15 is complete and gated (3f). The removal engine is from stage 1: an operand is
classified by `lstat`, checked (filesystem root, pseudo-filesystems, baskets, mounted
subtrees), and moved into `<fs-root>/.trash/<uid>/` by one
`renameat2(RENAME_NOREPLACE)` with a journal record around it. Stage 2 added the rest
of the `rm` option surface: `-f -i -I -r -R -d -v --`, `--interactive=MODE`,
`--one-file-system`, `--allow-mounted-subtrees`, `--fail-fast`,
`--preserve-root[=all]`, `--no-preserve-root`, `--dry-run`, `--help`, `--version` and
the leading-hyphen hint.

Stage 3 is complete: every basket mode has landed (`--list`, `--restore`, `--purge`,
`--fsck --compact`, `--init`), and with it every option this build parses is
implemented. The `not implemented at this build stage` report and the `--help` note
that named the pending options are gone from the running program — the machinery
behind them stays, derived from the parser's own list, for the day a build parses
more than it runs (FR-30, NFR-4). What remains of the roadmap is stage 4: the
hardening and delivery gate of §15.

`--list` is the basket read on its own, and it is read-only by construction: it
prints the objects this filesystem's basket holds, which one of them a record still
describes, and the two kinds of damage a basket can have — an object whose record says it
is here but which is gone (`missing`), and an object that is here while no record accounts
for it (`orphan`). It opens the basket for reading and creates nothing, so a listing of a
filesystem that never had a basket says so and leaves the filesystem as it found it
(FR-50, FR-51).

Under the table the program prints one summary line, and its shape is part of the answer:
`<N> entries, <size> bytes, trash: <path>, free: <bytes>`. `<N>` and `<size>` count the
rows above it, including the rows marked `missing` — those objects are gone from the basket
while their records are not, and the record is what the listing is about. `trash:` names the
basket the rows came from, `free:` is bytes available on its filesystem, `?` where the
filesystem would not answer.

`--list --json` prints one JSON object per line, with the field names of the journal. Its
names are escaped with the journal's byte convention, and a reader outside this program has
to know it: every byte of a name above `0x7F` is written as `\u00XX`, so `\u00e9` in the
output is the single byte `0xE9`, not U+00E9 — which on disk would be `0xC3 0xA9`. A file
name is a byte string (NFR-8), and this is the only escaping that keeps the line valid JSON
*and* returns the same bytes, so an `id` read here can be given back to `--list` or
`--restore` unchanged. A general-purpose JSON decoder hands back code points instead: to
recover the name, map each escape in `U+0080..U+00FF` back to one byte. The same applies to
`src` and to `trash`, the basket path: all three are paths, and a path that lies about one
byte is a path to somewhere else. The remaining fields (`utc`, `type`, `mode`, `err`) are
written by this program from a fixed alphabet, so they arrive as plain ASCII.

## Quick start

The basket appears on the first move, at the root of the operand's filesystem
— provided that root is writable by the caller. On a stock system `/` is
root-owned, so the first move is refused with the FR-28 message
(`cannot create '/.trash': Permission denied (create it as root: trash --init /)`);
run `sudo trash --init /` once, or work on a mount the caller can write.

```sh
go build -o trash ./src                  # or copy a built binary onto your PATH
sudo trash --init /                      # once per filesystem, as root
trash notes.txt                          # notes.txt moves to <fs-root>/.trash/<uid>/
trash --list                             # the listing names the id of every entry
trash --restore 261204130842-notes.txt   # back to where it came from
```

`--init` creates the basket the requirements name (`1777 root:root`, FR-57);
a move never needs it on a filesystem whose root the caller can write. The
full option surface is `rm`'s plus the extensions `--help` lists; the
differences are the §11 table below.

## Bringing an object back

`--restore` takes an object out of the basket and puts it back where its record says it
came from. It needs to be told what to restore — one or more ids, `--restore=<id>`,
`--path=<original path>` or `--all` — and it says so rather than guessing
(FR-52). Ids come from `--list`, and `--list --json` is the way to read them out of a
script.

```sh
trash --list --all
trash --restore 261204130842-notes.txt      # back to the path it was trashed from
trash --restore --all
trash --restore --to=/tmp/z 261204130842-notes.txt
```

The rules worth knowing before you rely on it:

* **Nothing is overwritten.** If something already sits at the path the object returns to,
  the restore is an error, the object stays in the basket, and the message names the flag
  that would change the answer: `-f` puts it next to what is in the way as
  `<name>.restored-1` (FR-53). A symbolic link in the way counts as something sitting
  there; the object is never moved *through* it. The suffix counts up — `.restored-2`,
  `.restored-3` — and stops at the file-name limit: a name so long that even one suffix
  does not fit is refused (`no free name left in '<directory>'`) rather than truncated.
* **No directories are created.** The object returns to the directory it came from; if that
  directory is gone, that is the error, and `--to=<dir>` is how you name a directory that
  does exist. `--to` has to be an existing directory, and neither `--to` nor a record can
  put an object inside a trash directory: the destination is checked where it is, so a
  basket, a basket on another filesystem and a symlink that walks into one are all refused.
  The check is on the resolved path's components, so an ordinary directory that merely has
  the trash name — `~/proj/.trash/` you made yourself — is refused as a destination too.
  That is the same price the removal side pays (X-11), and renaming the directory, or the
  basket with `TRASH_DIRNAME`, is the way round it. Restoring into the basket would leave an
  object there that no record accounts for, which is the discrepancy `--list` reports as an
  orphan and a later `--purge` would be offered for deletion.
* **A record is trusted only while it is true.** The object has to be in the basket, its
  `mode` and modification time come back because the same inode moves, and its owner is
  whoever restored it. A record of an interrupted (`staged`) or failed (`error`) operation,
  or one in a state this program does not know, is refused with the reason and a pointer to
  `--fsck`: a mode that writes is not allowed to guess its way past a journal that
  contradicts the directory.
* **It reads the basket, it does not build one.** Asking for a restore on a filesystem that
  never had a basket changes nothing. `--restore --all` on a basket that holds nothing says
  so in one line (`nothing to restore: …`) and exits 0; an id or a `--path` that the basket
  has no record of is an error, because those name one thing and silence would not be an
  answer about it.
* **Success is silent**, like `rm`. Errors go to stderr and name the id they are about; one
  record that cannot be restored does not stop the others, and the exit code says that not
  everything asked for was done (D3-17).
* **An option's value is written with `=`**: `--to=/tmp/z`, `--path=/srv/notes`. A space
  there is not an argument position — `--to /tmp/z` leaves `--to` without a value and the
  path becomes an id — so the answer is `option '--to' requires an argument` and nothing is
  moved. This is not a difference from `rm`: `rm` has no option that requires a value, and
  the two that take one (`--interactive`, `--preserve-root`) need `=` there too —
  `rm --interactive bogus` and `rm --preserve-root bogus` treat `bogus` as a file, exactly as
  this build treats it as an operand.

## Preparing the basket

`--init` is what a root runs once per filesystem to make the basket the way the
requirements name it (FR-57, FR-25):

```sh
sudo trash --init /            # /.trash at 1777 root:root, /.trash/0 at 0700
sudo trash --init -v /srv/np   # and say what was created
```

The rules worth knowing before you rely on it:

* **It is root's mode, and refuses before the first syscall otherwise.** On a
directory the caller owns, `mkdirat` would succeed and leave a basket of the wrong
owner — which FR-57 does not promise and the next run would trust — so a non-root
run is refused with `refusing to init: --init requires root (uid 0)` and creates
nothing.
* **Each operand names a filesystem, not a path.** The basket is built at the root
  of the operand's filesystem (the mount table's answer, or the `st_dev` walk behind
  it); the operand need not exist, and two operands on one filesystem build one
  basket, created and reported once.
* **A correct basket is left alone.** `--init` on a filesystem that already has one
  exits 0 without changes; an unsafe one — world-writable without the sticky bit,
  owned by another uid, a symlink where the directory must be — is refused with the
  FR-26 message (`unsafe trash directory …`) and left as it was: an unsafe basket is
  for its owner to fix.
* **`-v` reports what was created, nothing else** (`created '<path>'` per component).
  A run that changed nothing says nothing, and the second run of any filesystem
  never prints a line.

## Inspecting the basket

`--fsck` compares the basket of the current filesystem with its own journal and
answers with the discrepancies it finds (FR-56):

```sh
trash --fsck                  # what is wrong, if anything
trash --fsck --compact        # and clean the journal of what is settled
```

The rules worth knowing before you rely on it:

* **It reads, and without `--compact` it changes nothing.** The basket is opened
  through the same read-only entry point `--list` uses: a filesystem that never had a
  basket is told so (`nothing to check: …`) and left as it was, exit 0.
* **The report goes to stdout, one line per discrepancy** — `missing` (a live record
  whose object is gone), `orphan` (an object no record accounts for), `staged` (a move
  that did not complete), `unknown` (a state this program never writes) and
  `conflict` (a record that contradicts the directory, in both directions). A
  malformed journal line is counted and its FR-44 message goes to stderr; the scan
  does not stop at it. Success is silent: **exit 0 means no discrepancies**, exit 1
  means at least one was reported — including a basket the check could not read.
* **`--compact` rewrites the journal and nothing else** (FR-45): settled records
  (`restored`, `purged`) and malformed lines are dropped, a `trashed` record whose
  object is gone is written as `missing` — the verdict `--fsck` itself printed — and
  every other line is kept byte for byte. The file can only shrink, a second run
  changes nothing, and everything that was restorable stays restorable. The rewrite
  is tmp + fsync + rename + fsync of the directory under the journal's lock; the
  rename is the commit point, and a failure before it leaves the journal intact.
  Objects are never touched: an orphan stays an orphan and is reported again.

## Removing an object for good

`--purge` is the only place in this program where anything is deleted. It takes what the
basket holds — one or more ids, `--all`, or `--older-than=<N>d|<N>h|<N>m` — removes those
objects and closes their records, and the basket stops describing them (FR-55).

```sh
trash --list --all
trash --purge 261204130842-notes.txt   # one id; the question still comes
trash --purge --all
trash --purge --older-than=30d         # what the journal says is 30 days old
```

The rules worth knowing before you rely on it:

* **It asks before it removes, and one question covers the whole selection** — including
  ids named on the command line, because the answer is about what will be gone, not about
  how the selection was written: `trash: purge 2 objects (1 of them missing), 4096 bytes? `.
  `-f` is the answer "yes" and asks nothing. Without it, where stdin is not a terminal the
  run refuses (`refusing to purge: stdin is not a terminal (use -f)`) and leaves every file
  where it is (D3-23).
* **A record that is already damage is removed like any other.** An object whose file is
  gone is purged too — closing the record is the point — and the question counts it as an
  object without promising bytes for it, so the answer is never about something that is not
  there (D3-24, D3-25).
* **`--older-than` judges the journal, not the file.** It reads the recorded `utc`, so a
  record whose time cannot be read is reported and left out of that selection rather than
  assumed old; an explicit id or `--all` takes it anyway (D3-26).
* **A directory is removed whole.** Files are unlinked one by one and directories bottom-up
  through the basket's own descriptor, with `O_NOFOLLOW` on every child: a symbolic link is
  unlinked and never followed, `..` never comes out of a directory listing, and a failure in
  the middle leaves the object where it was and says where it stopped (D3-27).
* **The record is closed after the object is gone, under the journal's lock.** The snapshot
  is taken under `flock`, the object is unlinked, the basket directory is fsynced, and only
  then is the record written as `purged` with a new `utc` and the original `src` kept. If
  that last write fails, the run says the object is gone but the index could not be updated
  and names `--fsck` — it does not report a success the journal cannot back (D3-22, D3-4).
* **It reads the basket, it does not build one.** A filesystem that never had a basket says
  so (`nothing to purge: … does not exist`) and exits 0, and so does a selection that holds
  nothing. An id the basket has no record of is an error naming that id, one record that
  cannot be purged does not stop the others, and the exit code says that not everything
  asked for was done.

## Migrating from `rm`

The option names and the everyday exit codes are `rm`'s, so a script that
checks `$?` keeps working in the everyday case — but "everyday" does real
work here: the §11 table below lists the rows that change the exit code or
whether an operand is accepted at all (X-3, X-4, X-12, X-13, X-18, X-19, X-21,
X-25, X-26), and `trash` refuses abbreviated long options where GNU accepts
them (X-25). Check §11 before switching a script. What changes first is the
meaning of the operation: `trash` moves, it does not delete. Three
consequences to weigh before `alias rm=trash`:

* **Disk space is not freed.** The object sits in the basket until `--purge`
  removes it. A script that cleans a scratch directory to reclaim space now has
  a two-step contract.
* **Recoverability is not a guarantee scripts can rely on.** Tools that delete
  secrets, session tokens or temporary keys rely on "gone means unrecoverable".
  Under `trash` the data is recoverable until purge — a feature for a human,
  a bug for them.
* **Messages differ.** `cannot move` where `rm` says `cannot remove`, quoting
  with C-locale semantics (X-9), and the rest of the §11 table — anything that
  greps `rm`'s output sees different text.

An alias is right for an interactive shell, where recoverability is exactly
what you want, and wrong for scripts and cron: aliases do not reach them
(non-interactive shells do not expand them), so the alias splits behaviour —
your interactive `rm` moves, your scripts' `rm` deletes — unless that split is
intended. When a script must really delete, `trash --purge` is the explicit
two-step, and the honest choice is to keep `rm` there.

## A cleanup policy

The basket grows until something purges it. A policy is a cron job or a systemd
timer; the implementation is outside this program's scope (Q-6), the shape is:

```ini
# ~/.config/systemd/user/trash-purge.service
[Unit]
Description=Purge trash entries older than 30 days

[Service]
Type=oneshot
ExecStart=%h/.local/bin/trash --purge --older-than=30d -f
```

```ini
# ~/.config/systemd/user/trash-purge.timer
[Unit]
Description=Purge trash older than 30 days, weekly

[Timer]
OnCalendar=weekly
Persistent=true

[Install]
WantedBy=timers.target
```

```sh
systemctl --user enable --now trash-purge.timer
```

`-f` is there because the purge question needs a terminal and a timer has
neither: `-f` is the answer "yes" written into the policy (D3-23). The policy
decides what "old" means; `--older-than` judges the journal, not the file
(D3-26). To see what such a policy would take before enabling it:

```sh
trash --list --state=trashed    # the live entries, with their ids
trash --list --state=missing    # records whose objects are already gone
```

`--state` takes the journal states (`staged`, `trashed`, `restored`, `purged`,
`error`) and the two verdicts `--list` reports (`missing`, `orphan`).

## tmpfs and `vfat`/`exfat`

Two filesystem kinds where the basket behaves differently, and both are
accepted:

* **tmpfs** is an ordinary filesystem (A-4): a basket on `/tmp` or `/dev/shm`
  is allowed. Its contents live as long as the mount does — a reboot wipes the
  basket and its journal, and an object moved there is gone for good at the
  reboot, not stored. Move on a disk-backed filesystem when recovery matters.
* **`vfat`/`exfat`** are supported with limits (§9). They have no sticky bit,
  so the basket cannot be made world-writable-with-restriction and the run
  says so once: `trash: warning: '<path>': filesystem 'vfat' does not support
  the sticky bit`. Names the filesystem cannot represent — a symlink, a fifo,
  a socket, a device node — get an ordinary OS error (FR-33), and the object
  stays where it was. The §8 row for `vfat` is specification text, not a
  measurement artifact: this machine's only `vfat` mount is `/boot`, and it is
  root-only (`drwx------ root root`, `fmask=0077`), so a non-root run cannot
  create `/boot/.trash`, and root runs are deferred to stage 5 (D4-2) — no
  live vfat move has been measured. What is established: the sticky-magic
  mapping behind the warning (`TestStickyBitUnsupported`) and the warning's
  code path.

## Build and test

```sh
go build -o trash ./src      # static binary, no dependencies, CGO not required
go test ./src/               # unit, corpus and guard tests
gofmt -l src                 # must print nothing
go vet ./src
```

The stage runs themselves — the gate, the corpus, the mutation matrix — go through
the container, so a destructive command in a run cannot reach the developer's files
(`AGENTS.md`, `docs/docker-gate.md`):

```sh
docker build -t trash-gate:dev .
bash scripts/gate.sh gate      # every step, one line per step, one verdict per check
bash scripts/gate.sh ac15      # AC-15 alone: a million-file tree, measured
bash scripts/gate.sh mutants   # the mutation matrix
```

The container has no host directory in it but this repository, mounted read-only; the
numbers it prints are container numbers and are labelled as such wherever they are
quoted. The commands above the container are the ordinary Go ones and work on any
machine with a Go toolchain.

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
docs/requirements.md specification
docs/stage2.md       stage 2 breakdown, measurements, substage reports
work/                local clone of coreutils, used as the behaviour reference
```

Files appear with the stage that implements them, so no empty placeholders are
carried ahead of time. Where a plan and the code disagree, the code is what is true:
`docs/stage2.md` describes the tree as it is and marks the rest as a plan.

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

## Deviations from `rm` (specification §11)

These are the differences this program keeps on purpose. Every row is one row of
§11 of [docs/requirements.md](docs/requirements.md), and
`TestReadmeSectionElevenMatchesTheSpecification` fails if the two lists drift apart
— an option that exists here and is not listed is a change in what the user believes
the run did, which is the one thing this file is not allowed to get wrong.

| # | Deviation | Reason |
| --- | --- | --- |
| X-1 | The operation is a `rename` into the basket, not an `unlink`; messages say `cannot move` where `rm` says `cannot remove` | the purpose of the tool |
| X-2 | `-v` prints `trashed '<arg>' -> '<path>'`, one line per operand | whole-tree `rename`, NFR-2 |
| X-3 | `--one-file-system` refuses the operand as a whole (GNU: warning + a partial skip, exit 0) | a whole-tree `rename` cannot be performed partially |
| X-4 | A subtree containing a mount point is refused (GNU removes it element by element) | D-23 |
| X-5 | `--no-preserve-root` is accepted and has no effect | `/` cannot be moved |
| X-6 | Moving a busy executable file is allowed (`rm` answers `ETXTBSY`) | `rename` does not require it |
| X-7 | The extensions `--list\|--restore\|--purge\|--fsck\|--init\|--dry-run\|--allow-mounted-subtrees\|--fail-fast` | the basket features |
| X-8 | A separate index `.trash/<uid>/index.jsonl` | the user's requirement |
| X-9 | Name quoting always uses C-locale semantics: bytes >= 0x80 are printed as \NNN, while `rm` in a UTF-8 locale prints them literally | stable output for scripts (NFR-8); measured by the corpus cases `q-utf8-accent`, `q-nonutf8` |
| X-10 | An operand whose last component is `.` or `..` is refused *before* the kernel is asked: `refusing to remove '.' or '..' directory: skipping '<arg>'` (FR-5). `rm` without `-r` reaches `EISDIR` first and prints `cannot remove 'dir/.': Is a directory`; with `-f` and a missing parent (`rm -f missing/.`) `rm` leaves silently with 0, `trash` refuses and exits 1 | a `rename` into the basket inside the tree being moved is `EINVAL`/`ELOOP`, not "the file was not deleted"; refusing by the written name is cheap and predictable. Exit code without `-f` matches `rm` (1). Corpus: `dot-plain`, `dot-component`, `dotdot-component` |
| X-11 | Any operand whose resolved path contains a `.trash` component (or the basket name from `TRASH_DIRNAME`) is refused, even when it is not a basket: `rm` would move `~/.cache/.trash/notes`, `trash` answers `already in a trash directory` | FR-24 requires refusing always, and "is this the basket of this filesystem" cannot be checked without writing into it; a false refusal here is one extra line of output, a false permission is a basket inside a basket. There is no bypass flag: if such a path is ever needed, FR-24 is what has to be revisited |
| X-12 | An empty directory whose contents cannot be read is refused with `-d`: `trash: cannot move '<arg>': Permission denied`, where `rm -d <arg>` moves it with exit code 0. The same with `-i`: `rm -i -d` on a mode `300` directory prints `attempt removal of inaccessible directory '<arg>'? ` and moves it after `y`, `trash` prints the refusal and exits 1; the FR-12 question about an inaccessible directory is never printed here, in any access mode | "empty" is a fact about the contents, and the contents are unavailable without reading them; the kernel does not check emptiness on `rename`, so moving "blind" would carry away a non-empty directory as if it were empty. One extra refusal is cheaper than losing contents. AC-3 (stage 2) compares this difference |
| X-13 | A filesystem that rejects `RENAME_NOREPLACE` answers `renameat2` with `EINVAL` (on 6.18.42: `9p`, `nfs`, `orangefs`, `ocfs2`, `ecryptfs`, `vboxsf`, `fuse`); `trash` refuses the move: `cannot move '<arg>': filesystem refused the non-replacing rename (<OS answer>)`, exit 1, and `-f` does not hide it (FR-8, AC-27). `rm` performs such a move | refusing is the only honest outcome: the alternative (`rename` without the flag) would overwrite an existing name, which is the one data-loss race window (NFR-4). The fallback was withdrawn in rev.16: it was ordered for `EOPNOTSUPP`, which Linux never returns, because VFS checks the destination itself (`fs/namei.c:5283-5284`) and `renameat2(2)` answers `EINVAL` to an unknown flag. The message names the refused operation and quotes the OS answer but not the cause: `EINVAL` is also "the filesystem cannot represent this name" (§8, `vfat`), and one errno does not identify a cause |
| X-14 | A refusal inside a `-r` tree names the operand, not the first unavailable child, and in one case `trash` succeeds where `rm` fails. Measured 2026-11-28: on a mode `555` directory with a child, `rm -f -r d` gives `cannot remove 'd/f': Permission denied`, `trash -f -r d` gives `cannot move 'd': Permission denied` (both exit 1, tree intact); on a mode `300` directory (writable, unreadable) `rm -f -r u` gives `cannot remove 'u': Permission denied` and exit 1, while `trash -f -r u` moves the tree with code 0 | whole-tree `rename` (FR-35) does not walk the tree, so the engine has no list of children to name the error after, and `rename` does not need read permission on the directory it moves. Walking the tree (`NFR-2`, AC-15) would be the only price of matching here. The refusal loses no data: the object stays where it was |
| X-15 | The wording of the empty-directory question with `-r`: `rm` prints `remove [write-protected ]directory '<arg>'? `, `trash` prints `descend into [write-protected ]directory '<arg>'? ` (measured 2026-11-28: `rm -i -r` on an empty mode `755` directory prints `remove directory 'e'? `, `trash -i -r` prints `descend into directory 'e'? `; with `-d` the wording matches) | `rm` distinguishes an empty from a non-empty directory because it looks inside before asking; `trash` does not read the contents under `-r` (FR-35, NFR-2, AC-15: not one `getdents`), and FR-12 gives a directory the `descend into` form under `-r`. The meaning of the question is the same: everything inside goes with it, empty or not |
| X-16 | The question under `-r` is asked *once per operand*, not once per object: on the tree `d/{f1,sub/f2}` `rm -i -r d` asks 6 questions (`descend into directory 'd'?`, `remove regular file 'd/f1'?`, `descend into directory 'd/sub'?`, `remove regular file 'd/sub/f2'?`, `remove directory 'd/sub'?`, `remove directory 'd'?`), `trash -i -r d` asks one: `descend into directory 'd'? ` | whole-tree `rename` (FR-35) performs one operation on the tree, and FR-12/FR-13 ask before it; asking per object would mean walking the tree (`getdents`), which NFR-2 and AC-15 forbid. Agreeing to that one question is agreeing to carry the contents away, and `descend into` is what says so |
| X-17 | The question under `-i -d` on a *non-empty* directory: `rm -i -d nn` prints `cannot remove 'nn': Is a directory` and exits 1, `trash -i -d nn` prints `cannot move 'nn': Directory not empty` and exits 1; the object stays in both cases (measured 2026-11-28) | `rm` asks the kernel, and `unlinkat` on a directory answers `EISDIR`; `trash` checks emptiness itself, because the kernel does not check it on `rename` (the same reason as X-12). The difference is only in the text: the exit code and the state of the object coincide |
| X-18 | A directory *without write permission* (mode `555`, `500`, `544`) is removed by `rm` where `trash` will not move it: `rm -r e`, `rm -d e`, `rm -i -r e` remove an empty one with code 0, `trash` answers `cannot move 'e': Permission denied` and exits 1, and the directory stays (measured 2026-11-28 in all three modes) | `rename` needs write and search permission on the directory being moved, because the `..` entry inside it has to be rewritten; `unlink` needs permission only on the parent. This is one case where `rm` is more permissive than `trash`, and it is the kernel's rule, not this program's |
| X-19 | An operand with a *trailing slash after a non-directory* is moved where `rm` refuses: on a file `f`, a symlink `fl` to a file and a dangling symlink `dd`, `rm f/`, `rm fl/`, `rm dd/` give `cannot remove '<arg>': Not a directory` and exit 1, `trash` moves the object with code 0; on a symlink `l` to a directory `rm l/` gives `Is a directory` and `trash` moves the symlink itself; `f//` behaves like `f/`, and `./f/` is moved here too (measured 2026-11-28). Operands ending in a real directory (`d/`, `-r d/`, `-d d/`) agree with `rm`, and those are the ones in the corpus (`dir-trailing-slash`) | `rm` hands the name to the kernel, and with a trailing slash the kernel demands a directory; `trash` splits the path into directory and name itself (FR-20 normalizes the path and drops empty trailing components), so `f/` is the same operand as `f`, and `rename` is indifferent to the trailing slash. Refusing here would take away something the user explicitly named; nothing is lost — the moved object lies in the basket and comes back with `--restore` (stage 3). AC-3 is the check this row was written for, and the harness states plainly that the corpus has no case for the diverging half (`docs/stage2.md` §2.2 lists X-19 among the rows the corpus does not exercise): the numbers above are from the hand measurement of 2026-11-28, and only the matching half (`dir-trailing-slash`) is regression-covered |
| X-20 | An operand the checks have already refused is *not asked about*. Measured 2026-11-29: `rm -i /proc/kcore` prints `remove write-protected regular file '/proc/kcore'? ` and only then fails on `Permission denied` (exit 1); `trash -i /proc/kcore` prints only `cannot move '/proc/kcore': pseudo filesystem 'proc' is not supported` (exit 1). Same on `-i /dev/null` (`rm` asks about a `character special file`) and `-i /dev/loop0` (`block special file`). On an object inside a basket `rm -i` asks `remove regular file '…'? ` and after `y` deletes it with code 0, `trash` answers `already in a trash directory` and exits 1 — there the difference is set by the refusal of FR-27, not by the order of the question. On a non-root of a filesystem with `-r` (`rm -i -r /dev/shm`) `rm` prints `descend into directory '/dev/shm'? ` and after `n` exits 0, `trash -i -r /dev/shm` prints `cannot move '/dev/shm': filesystem root` and exits 1. On `/` itself nobody asks: `rm -i /` answers `cannot remove '/': Is a directory`, `rm -i -r /` prints the two-line failsafe (FR-4), and `trash -i -r /` prints the same two lines | The checks of FR-21–FR-25 answer before the question and make no sense if consent cannot change the outcome: asking “should I take what I cannot take” is a promise the program cannot keep. A false question is worse than none: the user is asked about an object that will not be moved anyway, and agreeing changes nothing. In none of these cases does `trash` touch the object; the exit codes on refusal match `rm`, except where a different clause decides — an object inside a basket (FR-27) and the root of a filesystem with `-r`. FR-4, FR-21, FR-23 and FR-27 are the checks that refused this operand, FR-25 is the one that prints the refusal |
| X-21 | If the question has *nowhere to be printed*, the object is not moved: `rm -i f 2>/dev/full` prints the question into the failed stream, reads the answer and *moves* the file (exit 1); `trash -i f 2>/dev/full` leaves the file where it was (exit 1, `write /dev/stderr: no space left on device`; measured 2026-11-29). With fd 2 closed the difference is only in the code — `rm` exits 1 with `error closing file: Bad file descriptor`, `trash` exits 0, because it temporarily runs with `/dev/null` in place of the closed fd 2 (X-7) | a question never sent is not a question: the user did not see what was being asked, and the move already happened. Here the program chooses the refusal, that is, it leaves the object where it lay; `rm` in the same case takes the file away silently. The direction of the error was chosen deliberately conservative: a silent refusal is read by the user as “did not do it”, a lost file is not. AC-3 is the check this row was written for; the corpus has no case for it (`docs/stage2.md` §2.2 lists X-21 among the rows the corpus does not exercise), so the numbers above are from the hand measurement of 2026-11-29 |
| X-22 | The command half of the FR-7 hint (`Try 'trash ./-foo' to remove the file '-foo'.`) quotes *non-printable bytes* as they are, where `rm` rewrites them in `$'\N'` form (measured 2026-11-30: 19 of 108 names with `\t`, `\n`, `\x01`, UTF-8). For names made of printable bytes the two forms are identical | the hint has to be a command that can be pasted, and the quoting of the name in the *text* of the message follows X-9; the command line is built by the same rules as the operand the user typed |
| X-23 | The text of `--help` and `--version` is `trash`'s own and cannot match `rm`: `rm` prints the GNU option list and its version (`rm (GNU coreutils) 9.11`), `trash` prints its own usage, an `EXTENSIONS (not part of rm)` block (FR-2d), and a four-line `--version`: `trash (linux-trash) <version>`, the GPLv3 line (the `LICENSE` file in the repository root) and the two standard GNU notices — about redistribution and about there being no warranty. There is no “Written by” line: the repository does not name an author that could be printed there. Corpus cases: `f-then-version`, `operand-then-version`, `version-then-bogus`, `version-then-dashdash`, `help-then-bogus` | FR-2 requires printing what `rm` does not have, including the list of extensions; copying `rm`'s help would describe a program `trash` is not. The copyright of `rm`'s text is a separate reason not to. In AC-3 this is rule `R-help`: the exit code, the stream, and the presence of the usage and the extensions block in the output are compared; no other requirement asks for a byte match here |
| X-24 | The program name inside the messages: `Try 'trash --help' for more information.`, `Try 'trash ./-foo' to remove the file '-foo'.`, `for each file, try: trash --help` — where `rm` prints `rm`. A-2 covered the `trash:` prefix but not the name inside the line; the corpus has 9 cases (`bogus-then-help`, `bogus-then-version`, `force-with-arg`, `invalid-short-option`, `leading-hyphen`, `no-operand`, `recursive-with-arg`, `unrecognized-option`, `interactive-bad-when` — the ninth was added in rev.21: the golden of that case carries `Try 'rm --help'` too), outside them any hint of FR-7 | The name has to be its own: a hint the user can paste into a shell must not send them to another program. Printing `rm` for a byte match would lie both to AC-26 and to FR-7. In AC-3 this is rule `R-name` |
| X-25 | Long options are not abbreviated: `trash` wants the whole name, while `rm` (GNU argmatch) accepts any unambiguous prefix — `--recur`, `--preser`, `--verbos`, `--interac=al`, `--h`, `--vers` work in `rm` and give `unrecognized option` here. The same rule applies to option *values*: `rm` accepts any unambiguous prefix of a value (`--interactive=a`, `--interactive=o`), `trash` wants the value whole (`invalid argument 'a' for '--interactive'` plus the list of allowed values); an empty value `--interactive=` is ambiguous for `rm` (`ambiguous argument ''`) and `trash` answers in the same wording. The refusal itself is printed byte for byte as `rm` does, up to the program name (X-24): the same text, the same `Valid arguments are:` block, the try-help line after it — it needs no separate comparison rule. The extra try-help line belongs only to a refusal on the *name* (`--no-pre`) | The options of `trash` are an addition to the `rm` list, and prefix uniqueness in an appended set is not stable: `--p` means nothing today, with `--path` it would mean one option, with `--purge` it becomes ambiguous — a script that worked yesterday gets a parse error or, worse, a different option. Refusing by the full name is the only form whose meaning does not change with a release. The special `--no-preserve-root` message was not kept: `rm` forbids abbreviating exactly that option because it switches the failsafe off — `--no-p` would silently drop the protection of `/` (rm.c, lines 319-323); here under strict parsing such an option does not parse at all, so a separate message would be an exception without a reason (rev.20: FR-4 and AC-7 brought in line; the reason clarified in rev.21). Full names parse as in `rm`, including `--name=value` for options without a value; AC-7 is where `--interactive=a` is checked, and AC-3 compares the option names against the recorded corpus |
| X-26 | Both `/` and any filesystem root are protected. The pair of failsafe lines (`it is dangerous to operate recursively on '<arg>'` + `use --no-preserve-root to override this failsafe`) is printed only when the operand resolves to `/` *and* `-r` is given; the text matches `rm` except for the program name (gl/lib/root-dev-ino.h), and the `(same as '/')` suffix follows how the operand was written — as `rm` does, because fts prints the path as typed (measured 2d: `rm --preserve-root=all -r //nix/store` prints `'//nix/store'`). Everything else where `rm` works is refused with the FR-23 line: a filesystem root that is not `/` (`rm -r /srv/np` would delete the tree), `/` without `-r`, `/` with `-d`, and `/` after `--no-preserve-root` — this flag switches nothing off here (X-5), so the line "use --no-preserve-root to override this failsafe" would promise what the flag does not do | `/` and a filesystem root cannot be moved: `.trash` would end up inside the tree being moved, and a `rename` into it answers `EINVAL` (FR-23). `rm`'s failsafe covers only `/` because it has no reason to move `/srv/np` at all — it deletes element by element; `trash` moves the tree with one `rename`, so its refusal is wider than the reference's, and both the user (README §11) and AC-3 have to see that. There is no corpus case for `/`: the harness runs `rm` against real paths and `/` is not in the corpus, so the behaviour is fixed by AC-7 and the unit tests instead of a golden file |

## License

GPL-3.0-or-later, see [LICENSE](LICENSE). `--version` prints the notice; the
correspondence between the two is a test, not a hope.
