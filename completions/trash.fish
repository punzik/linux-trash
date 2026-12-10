# fish completion for trash (linux-trash).
#
# The option surface follows the parser's table and the combination rules of FR-2b:
# the removal options belong to the removal mode, a selector belongs to its mode, and
# -f/-v are offered where the parser accepts them. src/completions_test.go asks fish
# what it offers and fails when an option of the table is missing or the hidden test
# option leaks in (FR-59).
#
# Values are written with '=', because the parser accepts no separated form:
# `--state=missing`, not `--state missing`.

function __trash_without_mode
    not __fish_seen_argument -l list -l restore -l purge -l fsck -l init
end

function __trash_force_allowed
    __trash_without_mode; or __fish_seen_argument -l restore -l purge -l init
end

function __trash_verbose_allowed
    __trash_without_mode; or __fish_seen_argument -l init
end

# Removal behaviour (FR-2b: rejected by every mode option).
complete -c trash -s f -l force -d 'ignore nonexistent files and arguments, never prompt' -n '__trash_force_allowed'
complete -c trash -s i -d 'prompt before every removal' -n '__trash_without_mode'
complete -c trash -s I -d 'prompt once before removing more than three files or a directory' -n '__trash_without_mode'
complete -c trash -l interactive -f -a 'never no none once always yes' -d 'prompt according to WHEN; without WHEN, always' -n '__trash_without_mode'
complete -c trash -s r -l recursive -d 'move a directory with all its contents' -n '__trash_without_mode'
complete -c trash -s R -d 'move a directory with all its contents (same as -r)' -n '__trash_without_mode'
complete -c trash -s d -l dir -d 'move empty directories' -n '__trash_without_mode'
complete -c trash -s v -l verbose -d 'explain what is being done' -n '__trash_verbose_allowed'
complete -c trash -l one-file-system -d 'refuse an operand on a different device than its parent' -n '__trash_without_mode'
complete -c trash -l dry-run -d 'report what would move, change nothing' -n '__trash_without_mode'
complete -c trash -l allow-mounted-subtrees -d 'move a subtree with mounted directories inside' -n '__trash_without_mode'
complete -c trash -l fail-fast -d 'stop at the first error, skip the rest' -n '__trash_without_mode'

# Mode selectors: one mode per line, and a line is offered only while no other
# mode is on the command line (FR-2a).
complete -c trash -l list -d 'list the trash entries of this directory' -n 'not __fish_seen_argument -l restore -l purge -l fsck -l init'
complete -c trash -l restore -f -d 'move entries back; an operand is a source path' -n 'not __fish_seen_argument -l list -l purge -l fsck -l init'
complete -c trash -l purge -d 'delete entries; the only option that deletes' -n 'not __fish_seen_argument -l list -l restore -l fsck -l init'
complete -c trash -l fsck -d 'check the trash directories and their index' -n 'not __fish_seen_argument -l list -l restore -l purge -l init'
complete -c trash -l init -d 'create a trash directory in the root of a filesystem (root)' -n 'not __fish_seen_argument -l list -l restore -l purge -l fsck'

# --list selectors (FR-50).
complete -c trash -l all -d 'every entry of this filesystem' -n '__fish_seen_argument -l list -l restore -l purge'
complete -c trash -l all-fs -d 'the trash of every mounted filesystem' -n '__fish_seen_argument -l list'
complete -c trash -l fs -r -d 'only the filesystem PATH belongs to' -n '__fish_seen_argument -l list'
complete -c trash -l state -r -f -a 'staged trashed restored purged missing error orphan' -d 'only entries in this state' -n '__fish_seen_argument -l list'
complete -c trash -l json -d 'JSONL on stdout, no human-readable text' -n '__fish_seen_argument -l list'

# --restore selectors (FR-52, FR-53).
complete -c trash -l path -r -d 'entries from this path or from inside it' -n '__fish_seen_argument -l restore'
complete -c trash -l to -r -d 'restore into DIR, not where it came from' -n '__fish_seen_argument -l restore'

# --purge selector (FR-55).
complete -c trash -l older-than -r -f -d 'entries older than DURATION' -n '__fish_seen_argument -l purge'

# --fsck selector (FR-56).
complete -c trash -l compact -d 'rewrite the index' -n '__fish_seen_argument -l fsck'

# Informational options and the preserve-root failsafe pair: valid in every mode.
complete -c trash -l preserve-root -f -a 'all' -d 'refuse the root; with all also a mount point'
complete -c trash -l no-preserve-root -d 'accepted for rm compatibility; the root is never moved'
complete -c trash -l help -d 'display this help and exit'
complete -c trash -l version -d 'output version information and exit'

# Operands. --purge takes ids, --list takes ids or source filters, --fsck takes
# none: file names are never what these modes want, so file completion is off.
# --init and the removal mode take a path; a source path of --restore is an
# ordinary file name.
complete -c trash -f -n '__fish_seen_argument -l list -l purge -l fsck'
complete -c trash -f -a '(__fish_complete_directories)' -n '__fish_seen_argument -l init'
