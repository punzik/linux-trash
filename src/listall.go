package main

import (
	"fmt"
	"io"
	"syscall"
)

// --all-fs (FR-60; AC-29): which filesystems a listing covers, and the basket of each one.
//
// The enumeration reads the same mount table FR-20/D-3 already reads, and it takes each
// filesystem's root the way a move does — the mount point that covers the path *is* the
// root of that filesystem inside this namespace. That is the reason the path printed in
// the listing is the one a move on that filesystem would have used for `.trash`, instead
// of a second spelling of the same place invented here.
//
// Nothing in this file writes. The operations are a stat of a mount point, the read-only
// opening of a basket, a statfs and a print, so the NFR-4 guard sees no new call to
// permit — the same reason list.go states about itself, and the reason the two files are
// kept apart rather than one growing the other.
//
// The mode itself is here too, next to the enumeration it exists for: `--list --all-fs`
// reads the filesystems above and prints what they hold, and the one-filesystem listing
// of FR-50 stays in list.go. The two share the argument refusals of checkListArgs and
// nothing else.

// listFilesystems is the FR-60 enumeration: the mount points of the current mount
// namespace, one per filesystem, in the order the listing prints them.
//
// The FR-20 fallback is refused here rather than used, and that is the one place where
// FR-60 and FR-20 part ways. The device rule answers "which filesystem is *this* path
// on" — one filesystem, by construction. The question `--all-fs` asks is "which
// filesystems are there", and answering it with the device rule would print one basket
// with exit 0 while the other filesystems went unmentioned, which is the same lie a
// silent fallback tells in --list today, only wider.
//
// The second result says whether a mount point had to be given up on: FR-60 prints the
// rest and exits 1, so the caller needs the fact and not only the message.
func listFilesystems(stderr io.Writer) ([]string, bool, error) {
	entries, err := readMountTable(mountinfoPath())
	if err != nil {
		return nil, false, fmt.Errorf("cannot read the mount table: %w", err)
	}
	if len(entries) == 0 {
		return nil, false, fmt.Errorf("the mount table names no mount point")
	}
	sortMountEntries(entries)
	mounts, failed := dedupeFilesystemMounts(entries, lstatPath)
	for _, name := range failed {
		diagf(stderr, "warning: cannot stat the mount point %s, the filesystem it names is not listed", quoteName(name))
	}
	return mounts, len(failed) > 0, nil
}

// dedupeFilesystemMounts keeps the mount point of every filesystem it has not seen and
// returns the points it had to give up on, both in the order the listing prints them.
//
// The key is the device and the inode of the mount point's own directory: a filesystem
// mounted at two points is one basket with two doors, and listing it twice would show the
// user the same object twice and count it twice. The device alone is not enough, and the
// inode alone is not either — the pair is what the kernel itself uses to say "this is the
// same directory".
//
// What is deduplicated is therefore a *mount point*, not a filesystem's root directory:
// two bind mounts of two different subdirectories of one filesystem are two entries with
// two different baskets, and that is right, because a move onto either of them would take
// that mount point as its root and write into the `.trash` beside it.
//
// The stat is a parameter rather than a call so the comparison can be tested without two
// mounts: what needs pinning down is the rule, and creating a bind mount to test it would
// put a mount experiment into a package that otherwise mounts nothing.
func dedupeFilesystemMounts(entries []mountEntry, stat func(string) (syscall.Stat_t, error)) ([]string, []string) {
	kept := []string{}
	var failed []string
	// entries arrives sorted, so "first" is the shallowest path in print order: the
	// basket of a bind mount is listed once, under the path the table lists first, and
	// the same command on the same machine prints the same thing.
	seen := map[[2]uint64]bool{}
	for _, e := range entries {
		st, err := stat(e.mountPoint)
		if err != nil {
			failed = append(failed, e.mountPoint)
			continue
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			// A mount point that is not a directory is a bind-mounted *file* — a
			// container's /etc/hostname, /proc/interrupts — and such a file cannot be
			// the root of a filesystem that holds a basket: there is no directory in
			// it to look into. It is skipped without a word, which is not the same
			// thing as the unreadable case above: nothing went wrong here.
			continue
		}
		key := [2]uint64{st.Dev, st.Ino}
		if seen[key] {
			continue
		}
		seen[key] = true
		kept = append(kept, e.mountPoint)
	}
	return kept, failed
}

// checkListArgs answers the two refusals that both listings share, before either one
// opens anything.
//
// The value of --state is checked when the option was *given*, not when it is
// non-empty: `--state=` is a given option with an empty value, and X-25 refuses an
// empty value rather than letting it mean "no filter" — a filter that silently
// selects everything is the one answer a user did not ask for.
//
// An empty operand is refused for the reason L-5 gives for an empty option value, and
// it is the same accident: `--list "$FILTER"` with the variable unset arrives as one
// empty argument, an empty string is a substring of every recorded path, and the
// selection rule drops the working-directory scope as soon as an operand is given — so
// the command would answer about the whole basket while the user asked about the
// directory they are standing in. Nothing is named by an empty operand, so refusing
// costs the user nothing and guessing on their behalf costs the whole filter.
func checkListArgs(o *options) error {
	if o.value("--state") && !isListState(o.state) {
		return newArgmatchError("invalid", o.state, "--state", [][]string{listStateValues})
	}
	for _, op := range o.operands {
		if op == "" {
			return fmt.Errorf("an empty operand names no object and would list the whole basket")
		}
	}
	return nil
}

// listAllFSMode is FR-60: the baskets of every filesystem of the mount namespace, one
// after another.
//
// The selection runs per basket and not over the concatenation: the operands and --state
// are filters over the objects of one listing, and applying them once to a pile of
// objects from every filesystem would make the summary of a filesystem depend on what
// was found on another one.
func listAllFSMode(o *options, stdout, stderr io.Writer) int {
	baskets, degraded, err := readFSBaskets(stderr)
	if err != nil {
		return reportError(err, stderr)
	}
	for i := range baskets {
		items, err := selectListItems(baskets[i].items, o)
		if err != nil {
			return reportError(err, stderr)
		}
		baskets[i].items = items
	}

	// The exit status is decided once, after either printer has run. FR-60 states the rule
	// without limiting it to the human table: a filesystem that went unlisted is named on
	// stderr and the run fails, because a script reading the exit status has to be able to
	// tell — and a script reading the JSONL stream is exactly the script that would take a
	// partial listing for a complete one.
	code := exitOK
	if o.jsonOut {
		// FR-60 leaves the *stream* alone: the same JSONL, and each object already names
		// the basket it came from. A filesystem with no basket contributes no lines,
		// which is what it contributes to the table as well.
		code = writeListAllJSON(baskets, stdout, stderr)
	} else {
		printed := 0
		for _, b := range baskets {
			if !b.absent {
				printed++
			}
		}
		if printed == 0 {
			// No filesystem has a basket, so the answer is the one `--list` gives for a
			// filesystem without one: a header and a summary that says there is nothing
			// here and where the basket would be. Printing nothing instead would leave the
			// user with the warnings on stderr and no line saying what was found.
			//
			// Its status is kept rather than dropped: the fallback answers for the working
			// directory, and the working directory can be gone — an error there is an
			// error of the run and must not be answered with 0.
			code = listOneFSMode(o, stdout, stderr)
		} else {
			writeListAllTable(baskets, stdout)
		}
	}
	if degraded {
		return exitFailure
	}
	return code
}

// fsBasket is one filesystem's basket as FR-60 reads it: what the listing would print for
// that filesystem alone.
//
// free is the measurement the summary line reports and is -1 when the filesystem would
// not answer, the same `?` listMode prints for a filesystem it could not measure.
type fsBasket struct {
	mountPoint string
	uidPath    string
	absent     bool
	items      []listItem
	free       int64
}

// readFSBaskets reads the basket of every filesystem listFilesystems returned.
//
// A filesystem whose basket cannot be read is named on stderr and skipped, and the bool
// says that it happened: FR-60 asks for the rest of the listing rather than for a
// command that stops at the first broken door, because the answer the user wants —
// "where are my objects" — survives one unreadable filesystem. The fatal case is left
// alone: an unusable mount table is answered as an error by listFilesystems, since with
// no table there is no listing at all.
func readFSBaskets(stderr io.Writer) ([]fsBasket, bool, error) {
	mounts, degraded, err := listFilesystems(stderr)
	if err != nil {
		return nil, false, err
	}
	out := []fsBasket{}
	for _, mountPoint := range mounts {
		basket, err := readFSBasket(mountPoint, stderr)
		if err != nil {
			diagf(stderr, "warning: cannot read the basket of %s: %v", quoteName(mountPoint), err)
			degraded = true
			continue
		}
		out = append(out, basket)
	}
	return out, degraded, nil
}

// readFSBasket reads one filesystem's basket the way listMode reads the one it is on,
// from the same entry points: openTrashDirsReadOnly for the directory and its checks,
// listBasketItems for the journal and the objects. An absent basket is a fact about that
// filesystem and not a failure — the summary line reports N=0 for it, exactly as it does
// for the filesystem of a working directory with nothing in it yet.
func readFSBasket(fsRoot string, stderr io.Writer) (fsBasket, error) {
	dirs, err := openTrashDirsReadOnly(fsRoot)
	if err != nil {
		return fsBasket{}, err
	}
	defer dirs.close()

	basket := fsBasket{mountPoint: fsRoot, uidPath: dirs.uidPath, absent: dirs.absent, free: -1}
	if !dirs.absent {
		items, err := listBasketItems(destinationFD(dirs), stderr)
		if err != nil {
			return fsBasket{}, err
		}
		basket.items = items
	}
	if free, err := fstatfsFreeBytes(destinationFD(dirs)); err == nil {
		basket.free = free
	}
	return basket, nil
}
