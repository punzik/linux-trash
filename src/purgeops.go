package main

// The write side of --purge: one object, one name out of the basket. Everything that can
// put a name out of the filesystem lives in this file, so the destructive surface of the
// mode is a short list a reviewer can read at once rather than a trail through the selection
// code (NFR-4, D3-5). The primitive itself is in sys_linux.go next to the other syscalls,
// for the reason renameNoReplace is there: the guard reads the flag word of a raw call at
// the call site, and a flag that arrives through a parameter is a flag no rule can vouch
// for. What this file decides is *which* of the two an object gets, and that is the decision
// a reviewer has to be able to read in one place.
//
// The order per object is D3-4 and it is not negotiable:
//
//	unlinkat -> fsync of the basket directory -> append(state=purged)
//
// Between the first and the last step a crash leaves the record `trashed` with no object
// behind it, which is what --fsck reports as `missing`; the other order would leave an object
// deleted and a record saying it could be restored. D-10 settled that indeterminacy resolves
// towards the user seeing the truth.
//
// What the removal is relative to: the descriptor of the per-user directory this run opened,
// never a path. The id comes from the record and has passed usableObjectID in readIndex, so
// it is one name component with no separator (§3c), and every child of a tree is resolved
// relative to a descriptor opened with O_NOFOLLOW — a symbolic link is removed as a link and
// never followed, so nothing inside a tree can redirect the removal outside the basket
// (D3-27).

import (
	"bytes"
	"fmt"
	"syscall"
)

// purgeOne removes one selected record. It returns a *purgeFailure for anything the record
// itself is to blame for, so the loop can go on with the next one; any other error is a
// reason to stop the run, because it means the journal or a descriptor is failing and every
// remaining record would fail the same way.
func purgeOne(it purgeItem, dirs *trashDirs, journal *indexJournal) error {
	id := string(it.rec.ID)

	// The state gate first: it decides whether there is anything to do at all.
	if err := purgeableState(it); err != nil {
		return &purgeFailure{id: id, reason: err.Error()}
	}

	// The stamp is left empty so append gives it the time of this operation, the way a
	// restore does: the record describes this run, and the trashing time stays where a
	// history is read from — in the earlier records of the journal (FR-44).
	rec := it.rec
	rec.UTC = ""

	if !it.present {
		// D3-25: the object is already gone and the record is what is being removed. Nothing
		// is unlinked, so there is nothing to flush, and the only thing that can fail here is
		// the journal itself.
		if err := journal.journalCommitted(rec, statePurged); err != nil {
			return fmt.Errorf("cannot record the purge of %s: %w", quoteName(id), err)
		}
		return nil
	}

	if err := removeBasketObject(dirs.uidFD, id); err != nil {
		return &purgeFailure{id: id, reason: err.Error()}
	}

	// D3-4: the directory is flushed before the journal is allowed to say the object is gone.
	// One flush covers a tree as well: the entries of the subdirectories are gone with them,
	// and what remains to be made durable is the name in this directory.
	if err := fsyncFD(dirs.uidFD); err != nil {
		return fmt.Errorf("cannot flush %s: %w", quoteName(dirs.uidPath), err)
	}
	if err := journal.journalCommitted(rec, statePurged); err != nil {
		// The object is gone and the journal still says it is in the basket. This is the one
		// error where "nothing happened" would be the worst thing for the user to believe, so
		// the message says what was removed and who settles the record.
		return fmt.Errorf("purged %s but the index could not be updated: %s"+
			" (the record still says trashed; run trash --fsck)", quoteName(id), err)
	}
	return nil
}

// removeBasketObject removes one object from the basket directory. A directory is a tree
// that `-r` moved in with a single rename (FR-35), so it is taken apart bottom-up; every
// other kind of object is one name and one call (D3-27).
func removeBasketObject(dirFD int, name string) error {
	st, err := fstatAt(dirFD, name)
	if err != nil {
		return err
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		return removeBasketTree(dirFD, name)
	}
	return unlinkNameFD(dirFD, name)
}

// removeBasketTree removes a directory object and everything under it.
//
// The walk cannot leave the basket, and that is a property of the descriptors rather than of
// care taken on the way: the object is opened relative to the directory this run holds, each
// child is opened relative to its own parent descriptor with O_NOFOLLOW, a symbolic link is
// never opened as a directory (it is removed as the link it is), and `.` and `..` are skipped
// by name — the kernel does not emit them in getdents, and a name-based rule does not depend
// on what the filesystem chose to fill in (the same reason scanDirents skips them by name).
//
// A failure part-way leaves the object where it is and reports where it stopped: a tree that
// is half gone is not a tree that was purged, and the journal is not told otherwise.
func removeBasketTree(dirFD int, name string) error {
	fd, err := openatDir(dirFD, name, true)
	if err != nil {
		return err
	}
	defer closeFD(fd)

	entries, err := readBasketEntries(fd)
	if err != nil {
		return err
	}
	for _, e := range entries {
		isDir := e.dir
		if !e.known {
			// A filesystem that does not fill d_type in (DT_UNKNOWN): the type is asked of
			// the entry itself rather than guessed from the name, because guessing would
			// unlink a directory as a name and answer EISDIR, or recurse into a link.
			st, serr := fstatAt(fd, e.name)
			if serr != nil {
				return serr
			}
			isDir = st.Mode&syscall.S_IFMT == syscall.S_IFDIR
		}
		if isDir {
			if err := removeBasketTree(fd, e.name); err != nil {
				return err
			}
			continue
		}
		if err := unlinkNameFD(fd, e.name); err != nil {
			return err
		}
	}
	// The directory itself goes last, and the kernel refuses unless it is empty: a child that
	// could not be removed is a reason for this call to fail rather than a reason to look
	// away. ENOTEMPTY here would mean the walk above left something behind.
	return removeEmptyDirFD(dirFD, name)
}

// basketEntry is one name in a directory, with the type the filesystem reported and whether
// it reported one at all.
type basketEntry struct {
	name  string
	dir   bool
	known bool
}

// readBasketEntries lists one directory level. It is the read half of the tree walk and it
// stops rather than guessing: a record that cannot be interpreted ends the listing with an
// error, because the alternative is a removal that reports success over contents it never
// looked at.
func readBasketEntries(dirFD int) ([]basketEntry, error) {
	var out []basketEntry
	buf := make([]byte, 4096)
	for {
		n, err := syscall.Getdents(dirFD, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out, nil
		}
		rest := buf[:n]
		for len(rest) > 0 {
			if len(rest) < dirent64Name {
				return nil, syscall.EIO
			}
			recLen := int(uint16(rest[dirent64Reclen]) | uint16(rest[dirent64Reclen+1])<<8)
			if recLen <= dirent64Name || recLen > len(rest) {
				// The same layout rule list.go's direntNames enforces: a record whose length
				// does not reach past the fixed part has no name to read, and slicing into it
				// would panic inside a removal.
				return nil, syscall.EIO
			}
			record := rest[dirent64Name:recLen]
			if end := bytes.IndexByte(record, 0); end >= 0 {
				record = record[:end]
			}
			name := string(record)
			if name != "" && name != "." && name != ".." {
				typ := rest[dirent64Type]
				out = append(out, basketEntry{
					name:  name,
					dir:   typ == syscall.DT_DIR,
					known: typ != syscall.DT_UNKNOWN,
				})
			}
			rest = rest[recLen:]
		}
	}
}
