# trash: `rm`, but the files go to `.trash`

`trash` accepts the same options and operands as GNU `rm` and returns the same
exit codes, but instead of `unlink` it `rename`s each operand into
`<fs-root>/.trash/<uid>/YYMMDDHHMMSS-<name>` and records the original path in
`<fs-root>/.trash/<uid>/index.jsonl`. Nothing is ever deleted except by
`--purge` / `--fsck --compact`. An operand that cannot be moved stays where it
is, and the exit code says so.

Development documents -- the specification, the deviations table, the stage
reports and the reviews -- are in [dev/](dev/).

A Russian version of this file is [README.ru.md](README.ru.md).

## Quick start

The basket appears on the first move, at the root of the operand's filesystem
-- provided that root is writable by the caller. On a stock system `/` is
root-owned, so the first move is refused with the message
`cannot create '/.trash': permission denied (create it as root: trash --init /)`;
run `sudo trash --init /` once, or work on a mount the caller can write.

```sh
go build -o trash ./src                  # or copy a built binary onto your PATH
sudo trash --init /                      # once per filesystem, as root
trash notes.txt                          # notes.txt moves to <fs-root>/.trash/<uid>/
trash --list                             # the listing names the id of every entry
trash --restore=261204130842-notes.txt   # back to where it came from
```

`--init` creates the basket (`1777 root:root`); a move never needs it on a
filesystem whose root the caller can write. The full option surface is `rm`'s
plus the extensions `--help` lists; the differences are listed in the
deviations table in dev/. A manual page (`trash(1)`, with a Russian version)
ships with the binary.

## Listing the basket

`--list` is the basket read on its own, and it is read-only by construction: it
prints the objects this filesystem's basket holds, which one of them a record still
describes, and the two kinds of damage a basket can have -- an object whose record says it
is here but which is gone (`missing`), and an object that is here while no record accounts
for it (`orphan`). It opens the basket for reading and creates nothing, so a listing of a
filesystem that never had a basket says so and leaves the filesystem as it found it.

```sh
trash --list              # this filesystem's basket
trash --list --all        # every filesystem's basket
```

Under the table the program prints one summary line, and its shape is part of the answer:
`<N> entries, <size> bytes, trash: <path>, free: <bytes>`. `<N>` and `<size>` count the
rows above it, including the rows marked `missing` -- those objects are gone from the basket
while their records are not, and the record is what the listing is about. `trash:` names the
basket the rows came from, `free:` is bytes available on its filesystem, `?` where the
filesystem would not answer.

`--list --json` prints one JSON object per line, with the field names of the journal. Its
names are escaped with the journal's byte convention, and a reader outside this program has
to know it: every byte of a name above `0x7F` is written as `\u00XX`, so `\u00e9` in the
output is the single byte `0xE9`, not U+00E9 -- which on disk would be `0xC3 0xA9`. A file
name is a byte string, and this is the only escaping that keeps the line valid JSON
*and* returns the same bytes, so an `id` read here can be given back to `--list` or to
`--restore=<id>` unchanged. A general-purpose JSON decoder hands back code points instead: to
recover the name, map each escape in `U+0080..U+00FF` back to one byte. The same applies to
`src` and to `trash`, the basket path: all three are paths, and a path that lies about one
byte is a path to somewhere else. The remaining fields (`utc`, `type`, `mode`, `err`) are
written by this program from a fixed alphabet, so they arrive as plain ASCII.

## Bringing an object back

`--restore` takes an object out of the basket and puts it back where its record says it
came from. It needs to be told what to restore, and it says so rather than guessing: an id
is `--restore=<id>`, source paths are operands, `--path=<original path>` is the same
selection written as an option, and `--all` names the whole basket. Ids come from
`--list`, and `--list --json` is the way to read them out of a script.

```sh
trash --list --all
trash --restore notes.txt                     # from here, by the path it was trashed from
trash --restore=261204130842-notes.txt        # by the id --list printed
trash --restore --all
trash --restore --to=/tmp/z notes.txt
```

The source path is resolved against the working directory, so the name that was typed to
remove the object is the name that brings it back. The operand list is the one the move took:
several paths at once, `--` before a name that would otherwise be an option, and an option
after an operand. A directory operand selects every entry that came from inside it, as
`--path` does. An id is not a path and a path is not an id: `trash --restore=<id> notes.txt`
is refused on the command line, because the two names are matched by different rules.

The rules worth knowing before you rely on it:

* **Nothing is overwritten.** If something already sits at the path the object returns to,
  the restore is an error, the object stays in the basket, and the message names the flag
  that would change the answer: `-f` puts it next to what is in the way as
  `<name>.restored-1`. A symbolic link in the way counts as something sitting
  there; the object is never moved *through* it. The suffix counts up -- `.restored-2`,
  `.restored-3` -- and stops at the file-name limit: a name so long that even one suffix
  does not fit is refused (`no free name left in '<directory>'`) rather than truncated.
* **No directories are created.** The object returns to the directory it came from; if that
  directory is gone, that is the error, and `--to=<dir>` is how you name a directory that
  does exist. `--to` has to be an existing directory, and neither `--to` nor a record can
  put an object inside a trash directory: the destination is checked where it is, so a
  basket, a basket on another filesystem and a symlink that walks into one are all refused.
  The check is on the resolved path's components, so an ordinary directory that merely has
  the trash name -- `~/proj/.trash/` you made yourself -- is refused as a destination too.
  That is the same price the removal side pays, and renaming the directory, or the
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
  so in one line (`nothing to restore: ...`) and exits 0; an id, a path operand or a
  `--path` that the basket has no record of is an error, because those name one thing and
  silence would not be an answer about it.
* **Success is silent**, like `rm`. Errors go to stderr and name the id they are about; one
  record that cannot be restored does not stop the others, and the exit code says that not
  everything asked for was done.
* **An option's value is written with `=`**: `--to=/tmp/z`, `--path=/srv/notes`. A space
  there is not an argument position -- `--to /tmp/z` leaves `--to` without a value and the
  path becomes an operand -- so the answer is `option '--to' requires an argument` and
  nothing is moved. This is not a difference from `rm`: `rm` has no option that requires a
  value, and the two that take one (`--interactive`, `--preserve-root`) need `=` there too --
  `rm --interactive bogus` and `rm --preserve-root bogus` treat `bogus` as a file, exactly as
  this build treats it as an operand.

## Preparing the basket

`--init` is what a root runs once per filesystem to make the basket
(`1777 root:root`, with the per-user directories at `0700`):

```sh
sudo trash --init /            # /.trash at 1777 root:root, /.trash/0 at 0700
sudo trash --init -v /srv/data   # and say what was created
```

The rules worth knowing before you rely on it:

* **It is root's mode, and refuses before the first syscall otherwise.** On a
directory the caller owns, `mkdirat` would succeed and leave a basket of the wrong
owner -- which the next run would trust -- so a non-root
run is refused with `refusing to init: --init requires root (uid 0)` and creates
nothing.
* **Each operand names a filesystem, not a path.** The basket is built at the root
  of the operand's filesystem (the mount table's answer, or the `st_dev` walk behind
  it); the operand need not exist, and two operands on one filesystem build one
  basket, created and reported once.
* **A correct basket is left alone.** `--init` on a filesystem that already has one
  exits 0 without changes; an unsafe one -- world-writable without the sticky bit,
  owned by another uid, a symlink where the directory must be -- is refused with the
  message (`unsafe trash directory ...`) and left as it was: an unsafe basket is
  for its owner to fix.
* **`-v` reports what was created, nothing else** (`created '<path>'` per component).
  A run that changed nothing says nothing, and the second run of any filesystem
  never prints a line.

## Inspecting the basket

`--fsck` compares the basket of the current filesystem with its own journal and
answers with the discrepancies it finds:

```sh
trash --fsck                  # what is wrong, if anything
trash --fsck --compact        # and clean the journal of what is settled
```

The rules worth knowing before you rely on it:

* **It reads, and without `--compact` it changes nothing.** The basket is opened
  through the same read-only entry point `--list` uses: a filesystem that never had a
  basket is told so (`nothing to check: ...`) and left as it was, exit 0.
* **The report goes to stdout, one line per discrepancy** -- `missing` (a live record
  whose object is gone), `orphan` (an object no record accounts for), `staged` (a move
  that did not complete), `unknown` (a state this program never writes) and
  `conflict` (a record that contradicts the directory, in both directions). A
  malformed journal line is counted and its message goes to stderr; the scan
  does not stop at it. Success is silent: **exit 0 means no discrepancies**, exit 1
  means at least one was reported -- including a basket the check could not read.
* **`--compact` rewrites the journal and nothing else**: settled records
  (`restored`, `purged`) and malformed lines are dropped, a `trashed` record whose
  object is gone is written as `missing` -- the verdict `--fsck` itself printed -- and
  every other line is kept byte for byte. The file can only shrink, a second run
  changes nothing, and everything that was restorable stays restorable. The rewrite
  is tmp + fsync + rename + fsync of the directory under the journal's lock; the
  rename is the commit point, and a failure before it leaves the journal intact.
  Objects are never touched: an orphan stays an orphan and is reported again.

## Removing an object for good

`--purge` is the only place in this program where anything is deleted. It takes what the
basket holds -- one or more ids, `--all`, or `--older-than=<N>d|<N>h|<N>m` -- removes those
objects and closes their records, and the basket stops describing them.

```sh
trash --list --all
trash --purge 261204130842-notes.txt   # one id; the question still comes
trash --purge --all
trash --purge --older-than=30d         # what the journal says is 30 days old
```

The rules worth knowing before you rely on it:

* **It asks before it removes, and one question covers the whole selection** -- including
  ids named on the command line, because the answer is about what will be gone, not about
  how the selection was written: `trash: purge 2 objects (1 of them missing), 4096 bytes? `.
  `-f` is the answer "yes" and asks nothing. Without it, where stdin is not a terminal the
  run refuses (`refusing to purge: stdin is not a terminal (use -f)`) and leaves every file
  where it is.
* **A record that is already damage is removed like any other.** An object whose file is
  gone is purged too -- closing the record is the point -- and the question counts it as an
  object without promising bytes for it, so the answer is never about something that is not
  there.
* **`--older-than` judges the journal, not the file.** It reads the recorded `utc`, so a
  record whose time cannot be read is reported and left out of that selection rather than
  assumed old; an explicit id or `--all` takes it anyway.
* **A directory is removed whole.** Files are unlinked one by one and directories bottom-up
  through the basket's own descriptor, with `O_NOFOLLOW` on every child: a symbolic link is
  unlinked and never followed, `..` never comes out of a directory listing, and a failure in
  the middle leaves the object where it was and says where it stopped.
* **The record is closed after the object is gone, under the journal's lock.** The snapshot
  is taken under `flock`, the object is unlinked, the basket directory is fsynced, and only
  then is the record written as `purged` with a new `utc` and the original `src` kept. If
  that last write fails, the run says the object is gone but the index could not be updated
  and names `--fsck` -- it does not report a success the journal cannot back.
* **It reads the basket, it does not build one.** A filesystem that never had a basket says
  so (`nothing to purge: ... does not exist`) and exits 0, and so does a selection that holds
  nothing. An id the basket has no record of is an error naming that id, one record that
  cannot be purged does not stop the others, and the exit code says that not everything
  asked for was done.

## Migrating from `rm`

The option names and the everyday exit codes are `rm`'s, so a script that
checks `$?` keeps working in the everyday case -- but "everyday" does real
work here: the deviations table in dev/ lists the rows that change the exit code or
whether an operand is accepted at all, and `trash` refuses abbreviated long options where
GNU accepts them. Check it before switching a script. What changes first is the
meaning of the operation: `trash` moves, it does not delete. Three
consequences to weigh before `alias rm=trash`:

* **Disk space is not freed.** The object sits in the basket until `--purge`
  removes it. A script that cleans a scratch directory to reclaim space now has
  a two-step contract.
* **Recoverability is not a guarantee scripts can rely on.** Tools that delete
  secrets, session tokens or temporary keys rely on "gone means unrecoverable".
  Under `trash` the data is recoverable until purge -- a feature for a human,
  a bug for them.
* **Messages differ.** `cannot move` where `rm` says `cannot remove`, quoting
  with C-locale semantics, and the rest of the deviations table -- anything that
  greps `rm`'s output sees different text.

An alias is right for an interactive shell, where recoverability is exactly
what you want, and wrong for scripts and cron: aliases do not reach them
(non-interactive shells do not expand them), so the alias splits behaviour --
your interactive `rm` moves, your scripts' `rm` deletes -- unless that split is
intended. When a script must really delete, `trash --purge` is the explicit
two-step, and the honest choice is to keep `rm` there.

## A cleanup policy

The basket grows until something purges it. A policy is a cron job or a systemd
timer; the implementation is outside this program's scope, the shape is:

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
neither: `-f` is the answer "yes" written into the policy. The policy
decides what "old" means; `--older-than` judges the journal, not the file. To see what such a policy would take before enabling it:

```sh
trash --list --state=trashed    # the live entries, with their ids
trash --list --state=missing    # records whose objects are already gone
```

`--state` takes the journal states (`staged`, `trashed`, `restored`, `purged`,
`error`) and the two verdicts `--list` reports (`missing`, `orphan`).

## tmpfs and `vfat`/`exfat`

Two filesystem kinds where the basket behaves differently, and both are
accepted:

* **tmpfs** is an ordinary filesystem: a basket on `/tmp` or `/dev/shm`
  is allowed. Its contents live as long as the mount does -- a reboot wipes the
  basket and its journal, and an object moved there is gone for good at the
  reboot, not stored. Move on a disk-backed filesystem when recovery matters.
* **`vfat`/`exfat`** are supported with limits. They have no sticky bit,
  so the basket cannot be made world-writable-with-restriction and the run
  says so once: `trash: warning: '<path>': filesystem 'vfat' does not support
  the sticky bit`. Names the filesystem cannot represent -- a symlink, a fifo,
  a socket, a device node -- get an ordinary OS error, and the object
  stays where it was.

## Environment

Three variables exist, all of them off by default: an unset variable changes
nothing at all, and a malformed value is an error rather than a silent fallback.

| Variable | Meaning | Default |
| --- | --- | --- |
| `TRASH_MOUNTINFO` | read the mount table from this file instead of `/proc/self/mountinfo` | unset |
| `TRASH_DIRNAME` | the per-filesystem trash directory name | unset, i.e. `.trash` |
| `TRASH_FORCE_UID` | use `<root>/.trash/<uid>` of this uid | unset, i.e. `getuid()` |

All three are test hooks, not features: they exist so that tests can exercise
the per-filesystem layout without changing the process identity or the machine.
`TRASH_FORCE_UID` selects the *name of the subdirectory only* -- the directory
is created by and owned by the real uid, and the ownership checks compare
against the real uid, so it cannot reach another user's basket.

## Building

```sh
go build -o trash ./src      # static binary, no dependencies, CGO not required
```

Copy the binary onto your PATH, and install the manual pages from `doc/`
(`doc/trash.1`, and `doc/trash.1.ru` in Russian) next to it. The development
build, the test suite and the release gate are described in dev/.

## License

GPL-3.0-or-later, see [LICENSE](LICENSE). `--version` prints the notice.