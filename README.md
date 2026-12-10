# trash

<img align="right" width="260" src="ai-written.jpg" alt="AI-written">

*Written entirely with the models Qwen3.8-Flash-Next and Qwen4-35B-A3B, and
reviewed by Deepseek-V4.1-Flash.*

<br clear="right"/>

[Русская версия](README.ru.md)

`trash` is designed as a drop-in replacement for GNU `rm`. It takes the same
options and operands, but moves files and directories to a trash directory on
the same filesystem. To put them back, use `trash --restore`. See what changes
[before replacing `rm`](#before-replacing-rm).

## Build

You need Linux (amd64 or arm64) and Go 1.26 or later. From the repository root:

```sh
CGO_ENABLED=0 go build -o trash ./src
```

Put the binary in a directory on your `PATH`. The manual comes in
[English](doc/trash.1) and [Russian](doc/trash.1.ru). To read the English page
from the checkout, run `man -l doc/trash.1`.

## Shell completion

The completion scripts are in [completions/](completions). The build does not
install them. Copy the file for your shell to the directory it reads:

| Shell | File | Install as |
| --- | --- | --- |
| bash | `completions/trash.bash` | `/usr/share/bash-completion/completions/trash` |
| zsh | `completions/_trash` | `_trash` in a directory listed in `$fpath`, for example `/usr/share/zsh/site-functions/_trash` |
| fish | `completions/trash.fish` | `/usr/share/fish/vendor_completions.d/trash.fish` |

Start a new shell after copying the file. The completion offers the options of
the selected mode; values are written with `=`, as the program expects.

## Try it

From the repository root, create a file in a temporary directory, move it to the
trash, and put it back:

```sh
bin="$PWD/trash"
demo=$(mktemp -d) && (
    cd "$demo" &&
    printf 'test file\n' > notes.txt &&
    "$bin" notes.txt &&
    "$bin" --list &&
    "$bin" --restore notes.txt &&
    cat notes.txt
)
```

The listing shows `notes.txt` with its trash ID. The last line is `test file`.

If `trash` cannot create `.trash` because the filesystem root is not writable,
an administrator can prepare the trash directory once with
`sudo ./trash --init "$demo"`. `--init` uses the filesystem containing the given
path. It creates `.trash` at the root of that filesystem, not in the demo
directory. After initialization, rerun the example. If you can write to the
filesystem root, the first move creates the trash without `--init`.

## Find and restore files

To restore a file, run `trash` from the filesystem it was moved from.

```sh
trash --list                       # entries from the current directory
trash --list --all                 # the entire trash of this filesystem
trash --list --all-fs              # the trash of every mounted filesystem
trash --list --all --fs=/srv/data   # the trash of the filesystem holding /srv/data
trash --restore notes.txt          # match the original path relative to this directory
trash --restore --to=./recovered notes.txt  # into an existing directory
```

`--list --all-fs` walks the mount table of your namespace and prints the
trash of every filesystem that has one, each under its own summary line, with a
final `<N> entries, <size> bytes, <K> baskets` line when more than one filesystem
contributes. `--all` still means the whole trash of one filesystem, so
`--purge --all` and the rest keep working the way they did. A filesystem whose
root cannot be read is named on stderr and the run exits 1. A stale network mount
can make that stat wait; `--fs=PATH` answers for one filesystem instead.

To restore by ID, copy it from the listing and use `--restore=ID`. To restore a
whole directory that you moved with `trash -r`, use its original path. If you
specify a directory as the source path, the selection also includes files moved
from inside it.

Restore never overwrites an existing file. With `-f`, it tries a new name such
as `notes.txt.restored-1`. If the original parent directory is gone, give an
existing directory on the same filesystem with `--to=DIR`. Write option values
with `=`, not a space.

## Check or empty the trash

`trash --fsck` compares the files in the trash with their journal. `missing`
means the record is still there but the file is gone; `orphan` means the file
has no active record. `trash --fsck --compact` rewrites the journal without
deleting files from the trash.

Purge works on the trash of the current filesystem, and `--purge --all` never
reaches the other filesystems. Run `trash --list --all` from there before
purging, or `trash --list --all-fs` to see what the other filesystems
hold. `trash --purge --older-than=30d` permanently deletes entries based on when
they were moved to the trash, not when the files were last modified. To delete
just one entry, pass its ID after `--purge`. If the ID belongs to a directory,
the entire directory and its
contents are deleted. Purge asks once for confirmation, even for one entry.
`-f` skips the prompt and is required when stdin is not a terminal.

## Before replacing `rm`

`trash` accepts GNU `rm` options, including `-r` for directories and `-i` to ask
before each move. It does not accept abbreviated long options, and some checks
and error messages differ. `trash` refuses to move `/` or any other filesystem
root, even with `--no-preserve-root`. If a move fails, `trash` does not fall
back to deletion. If the file was moved but the journal could not be updated,
`trash` reports where the file is and tells you to run `trash --fsck`.

Try `trash` explicitly before making it a shell alias. Moving a file to the
trash does not free disk space. Keep `rm` in scripts that need to reclaim space
or cannot leave a file in the trash. A trash directory on
`tmpfs` does not survive a reboot. See `trash(1)` for filesystem limits and
`trash --help` for the option list.

## Environment

These variables are mainly for testing. Leave them unset for normal use.

| Variable | What it changes | Default |
| --- | --- | --- |
| `TRASH_MOUNTINFO` | File used to read the mount table | `/proc/self/mountinfo` |
| `TRASH_DIRNAME` | Name of the trash directory | `.trash` |
| `TRASH_FORCE_UID` | Name of the per-user subdirectory; ownership checks still use the real UID | Real UID |

Development documentation is in [dev/](dev/).

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
