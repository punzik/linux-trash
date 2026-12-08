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
// relative to a descriptor opened with O_NOFOLLOW. Links are never followed, and mount
// boundaries are checked on the actual descriptors before and during deletion (FR-55a).

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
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
		// is unlinked, so there is nothing to flush. Recheck after confirmation:
		// a name that appeared was not covered by the original selection.
		if _, err := fstatAt(dirs.uidFD, id); err != syscall.ENOENT {
			if err == nil {
				return &purgeFailure{id: id, reason: "object appeared after selection; run purge again"}
			}
			return &purgeFailure{id: id, reason: fmt.Sprintf("cannot verify that the object is missing: %v", err)}
		}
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

// removeBasketObject first walks the whole object without writing. Then it walks
// again, checking each newly opened descriptor, not trusting the earlier scan.
func removeBasketObject(dirFD int, name string) error {
	mount, err := purgeMountID(dirFD)
	if err != nil {
		return fmt.Errorf("cannot verify the basket mount: %w", err)
	}
	if err := walkPurgeObject(dirFD, name, name, mount, false); err != nil {
		return err
	}
	return walkPurgeObject(dirFD, name, name, mount, true)
}

// Linux exposes the mount of the opened object in fdinfo (since 3.15). Unlike
// st_dev, mnt_id distinguishes bind mounts of the same filesystem. Mountinfo
// path matching, including TRASH_MOUNTINFO, is not used for this check.
func purgeMountID(fd int) (uint64, error) {
	data, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(fd))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			if id, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err == nil && id != 0 {
				return id, nil
			}
			break
		}
	}
	return 0, fmt.Errorf("no valid mount ID in descriptor %d", fd)
}

func walkPurgeObject(dirFD int, name, path string, mount uint64, removing bool) error {
	fd, err := openatPathNoFollow(dirFD, name)
	if err != nil {
		return fmt.Errorf("%s: %w", quoteName(path), err)
	}
	defer closeFD(fd)

	id, err := purgeMountID(fd)
	if err != nil {
		return fmt.Errorf("%s: cannot verify mount boundary: %w", quoteName(path), err)
	}
	if id != mount {
		return fmt.Errorf("%s: refusing to cross a mount boundary", quoteName(path))
	}
	st, err := fstatFD(fd)
	if err != nil {
		return fmt.Errorf("%s: %w", quoteName(path), err)
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		return walkPurgeDirectory(dirFD, fd, name, path, mount, removing)
	}
	if removing {
		// unlinkat does not follow a link or remove a mounted entry, even if
		// the name changes between the descriptor check and the unlink.
		if err := unlinkNameFD(dirFD, name); err != nil {
			return fmt.Errorf("%s: %w", quoteName(path), err)
		}
	}
	return nil
}

func walkPurgeDirectory(dirFD, pathFD int, name, path string, mount uint64, removing bool) error {
	// Open the directory we already verified, not the name in its parent again.
	fd, err := openatDir(pathFD, ".", true)
	if err != nil {
		return fmt.Errorf("%s: %w", quoteName(path), err)
	}
	defer closeFD(fd)
	entries, err := readBasketEntries(fd)
	if err != nil {
		return fmt.Errorf("%s: %w", quoteName(path), err)
	}
	for _, child := range entries {
		if err := walkPurgeObject(fd, child, path+"/"+child, mount, removing); err != nil {
			return err
		}
	}
	if removing {
		if err := removeEmptyDirFD(dirFD, name); err != nil {
			return fmt.Errorf("%s: %w", quoteName(path), err)
		}
	}
	return nil
}

// readBasketEntries lists one directory level. It is the read half of the tree walk and it
// stops rather than guessing: a record that cannot be interpreted ends the listing with an
// error, because the alternative is a removal that reports success over contents it never
// looked at.
func readBasketEntries(dirFD int) ([]string, error) {
	var out []string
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
				out = append(out, name)
			}
			rest = rest[recLen:]
		}
	}
}
