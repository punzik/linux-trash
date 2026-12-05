package main

// The write side of --restore: one record, one rename. Everything that can put a file
// somewhere lives in this file, so the destructive surface of the mode is one screen a
// reviewer can read at once rather than a trail through the selection code (NFR-4).
//
// The primitive is renameat2(RENAME_NOREPLACE) between two directory descriptors (D3-2):
// the basket's per-user directory, taken from the basket this run opened rather than from a
// path, and the parent of the target, opened once here. No directory along the way is
// created, and the target name is never opened, so a destination that already exists —
// including one that is a symbolic link — is refused by the kernel with EEXIST rather than
// followed or replaced. That is all of the protection FR-53 asks for, and §11 of the
// specification stays honest about what it does not cover: whoever can replace a directory
// along the target path still decides where the object lands.

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
)

// restoreOne restores one selected record. It returns a *restoreFailure for anything the
// record itself is to blame for, so the loop can go on with the next one; any other error is
// a reason to stop the run, because it means the journal or a descriptor is failing and
// every remaining record would fail the same way.
func restoreOne(it restoreItem, dirs *trashDirs, journal *indexJournal, o *options) error {
	id := string(it.rec.ID)

	// The state gate first: it decides whether there is anything to do at all.
	if err := restorableState(it); err != nil {
		return &restoreFailure{id: id, reason: err.Error()}
	}

	target, err := resolveRestoreTarget(it, o, dirs)
	if err != nil {
		return &restoreFailure{id: id, reason: err.Error()}
	}

	// The parent of the target is the only path this mode opens for writing, and it is
	// opened once: the rename and the flush both use that descriptor, so nothing between
	// them can be redirected by replacing a component along the way (NFR-3).
	parentFD, err := openatDir(atFDCWD, target.dir, false)
	if err != nil {
		return &restoreFailure{id: id, reason: fmt.Sprintf("%s: %s", quoteName(target.dir), err)}
	}
	defer closeFD(parentFD)

	// The destination is checked where it is, not where the text about it says it is: the
	// directory is resolved through the descriptor the rename will use, so a `src` that
	// names the basket, a `--to` that names it, and a parent that is a symlink into it are
	// all refused by the same rule (D3-15).
	landed, err := resolvedFDPath(parentFD)
	if err != nil {
		return &restoreFailure{id: id, reason: fmt.Sprintf("%s: %s", quoteName(target.dir), err)}
	}
	if inside, why := destinationInBasket(landed); inside {
		return &restoreFailure{id: id,
			reason: fmt.Sprintf("%s is inside the trash directory%s", quoteName(landed), why)}
	}

	name, err := renameIntoBasket(it, dirs, parentFD, target, o)
	if err != nil {
		return err
	}

	// Both directories are flushed before the journal is allowed to say the object moved
	// (D3-4). The destination holds the object now, so a crash after this point leaves the
	// record claiming a move that no longer stands — `missing`, which --fsck owns — and the
	// object itself is never in doubt. Skipping the source directory would leave the other
	// shape of the same accident: a durable entry in a basket this run just emptied.
	if err := fsyncFD(parentFD); err != nil {
		return fmt.Errorf("cannot flush %s: %w", quoteName(target.dir), err)
	}
	if err := fsyncFD(dirs.uidFD); err != nil {
		return fmt.Errorf("cannot flush %s: %w", quoteName(dirs.uidPath), err)
	}

	// The record that closes a restore carries the source the object was trashed from, not
	// the directory it was placed into (§3b, AC-20): the journal is the history of the
	// object rather than a live index of the filesystem, and --to and the -f suffix are
	// facts about this run, visible in the shell a moment later. The stamp is left empty so
	// append gives it the time of this operation — the pair rule of FR-41 (one utc for a
	// staged/committed pair) is about a single move, and a restore is a different one.
	rec := it.rec
	rec.UTC = ""
	if err := journal.journalCommitted(rec, stateRestored); err != nil {
		// The object is back and the journal still says it is in the basket. This is the one
		// error where "nothing happened" would be the worst thing for the user to believe,
		// so the message says where the object is and who settles the record.
		return fmt.Errorf("restored %s to %s but the index could not be updated: %s"+
			" (the record still says trashed; run trash --fsck)",
			quoteName(id), quoteName(joinOperandPath(target.dir, name)), err)
	}
	return nil
}

// renameIntoBasket performs the move and returns the name the object ended up with.
//
// FR-53 gives the user a choice at the only point where the destination can disagree with
// the record: an occupied destination is an error, and -f turns it into a new name.
func renameIntoBasket(it restoreItem, dirs *trashDirs, parentFD int, target restoreTarget,
	o *options) (string, error) {

	id := string(it.rec.ID)
	name := target.name
	for n := 1; ; n++ {
		rerr := renameNoReplace(dirs.uidFD, id, parentFD, name)
		if rerr == nil {
			return name, nil
		}
		if errnoOf(rerr) != syscall.EEXIST {
			return "", &restoreFailure{id: id,
				reason: fmt.Sprintf("%s: %s", quoteName(joinOperandPath(target.dir, name)), rerr)}
		}
		if !o.ignoreMissingFiles {
			// The object stays in the basket, which is where it was, and the message names
			// the flag that would change the answer (FR-53).
			return "", &restoreFailure{id: id, reason: "destination exists (use -f)"}
		}
		// The suffix is derived from the recorded name rather than from the name the
		// previous attempt used, so the sequence does not stack suffixes on one object.
		// Trying is safe because NOREPLACE is what makes a name that appeared between two
		// attempts an error on the next attempt rather than an overwrite.
		next, ok := restoredName(target.name, n)
		if !ok {
			return "", &restoreFailure{id: id,
				reason: fmt.Sprintf("no free name left in %s", quoteName(target.dir))}
		}
		name = next
	}
}

// restorableState answers what the journal says about the object. Only `trashed` is a
// completed move with an object behind it; every other state is answered with the reason the
// record is not a restore instruction, because writing on the strength of a record that
// describes something else is how a damaged journal becomes a damaged filesystem.
func restorableState(it restoreItem) error {
	rec := it.rec
	switch rec.State {
	case stateStaged:
		// D3-1: the move was journalled and did not complete. Whether the object moved is a
		// fact about the basket that --fsck is written to settle; --restore has no mandate
		// to guess it, and guessing with a rename would be a write.
		return errors.New("operation did not complete (state staged), run --fsck")
	case stateError:
		// FR-42: the record says the move did not happen. The object is where it always was
		// and never entered the basket, so there is nothing here to bring back.
		return errors.New("the object was never moved (state error)")
	case stateRestored:
		return errors.New("the object was already restored")
	case statePurged:
		return errors.New("the object was already purged")
	case stateMissing:
		// Reachable only once --fsck writes it (§8), and the answer is about the object
		// rather than the state: the record is true and there is nothing to move.
		return fmt.Errorf("the object is not in the basket (state %s)", stateMissing)
	case stateTrashed:
		if !it.present {
			// The listing would call this `missing`. It is refused here rather than marked,
			// because the alternative is creating a file to match a sentence.
			return errors.New("the object is not in the basket")
		}
		return nil
	default:
		// A state this program never writes. --list shows such a record as an orphan (L-3);
		// restoring it would take the word of a journal line nobody can name.
		return fmt.Errorf("unknown state %s in the index, run --fsck", quoteName(rec.State))
	}
}

// restoreTarget is the place an object goes back to: a directory and a name, both derived
// from the record rather than from where the process happens to be standing.
type restoreTarget struct {
	dir  string
	name string
}

// resolveRestoreTarget computes the destination (D3-10, D3-12, D3-15). Every refusal here
// is a record that cannot be honoured without inventing where the file should go.
func resolveRestoreTarget(it restoreItem, o *options, dirs *trashDirs) (restoreTarget, error) {
	src := string(it.rec.Src)
	if !isRootedPath(src) {
		if src == "" {
			return restoreTarget{}, errNoSource(o)
		}
		if !o.value("--to") {
			// FR-41 requires an absolute path with the directory part resolved, so this is a
			// damaged record. Resolving it against the working directory would be the silent
			// answer: the object would land wherever the command happened to be typed.
			return restoreTarget{}, errors.New("recorded source is not an absolute path (use --to)")
		}
		// With --to the directory is the user's, and only the name has to come from the
		// record. The last component of a relative path is still well defined, and it is
		// what FR-41 would have stored; no component is resolved against anything.
		_, name := splitOperand(src)
		return restoreNamedTarget(name, o)
	}

	dir, name := splitOperand(src)
	if name == "" {
		return restoreTarget{}, errors.New("recorded source has no file name (use --to)")
	}
	if name == "." || name == ".." {
		// The same rule an operand is held to (checks.go): a record whose object is "the
		// directory itself" describes a thing a restore cannot move.
		return restoreTarget{}, errors.New("recorded source does not name a file")
	}
	if !o.value("--to") {
		return restoreTarget{dir: dir, name: name}, nil
	}
	return restoreNamedTarget(name, o)
}

// restoreNamedTarget is a destination whose directory came from --to and whose name came
// from the record.
func restoreNamedTarget(name string, o *options) (restoreTarget, error) {
	if name == "" || name == "." || name == ".." {
		return restoreTarget{}, errNoSource(o)
	}
	// --to is not opened here. The mode opens exactly one directory for writing — the parent
	// of the target — and it does that below, where the same open also answers whether --to
	// exists and what it resolved to. Opening it twice bought a second chance for the
	// directory to be swapped between the two looks and a second resolution whose answer the
	// write did not use; a --to that is not there fails on the one open as
	// `'<to>': no such file or directory`, which is the sentence this function used to give.
	// Being inside the basket is refused further down, on the resolved path of the open that
	// the rename will actually use (D3-15).
	return restoreTarget{dir: o.to, name: name}, nil
}

// destinationInBasket is D3-15's rule in the place where the destination is known for both
// of its sources — the record's `src` and `--to`. The comparison is the component test
// FR-24 holds an operand to, on the *resolved* path: a path inside any basket has a basket
// component, which is why the same test also covers a symlink that walks into one, and why
// it catches a basket on a filesystem other than this one, where a prefix test against
// <root>/.trash would be looking at the wrong root.
//
// The reason a mode that writes cannot let this through: the object would land inside a
// directory the listing scans for objects no record accounts for. --restore would have
// created the discrepancy FR-51 promises to report, and the next --purge would be offered
// the user's own file for deletion.
func destinationInBasket(path string) (bool, string) {
	name, err := trashDirNameFromEnv()
	if err != nil {
		// The env variable is refused elsewhere by the same helper; here it cannot make a
		// destination safe or unsafe, and the run's real answer comes from the rename.
		return false, ""
	}
	for _, component := range strings.Split(path, "/") {
		if component == trashDirName || component == name {
			if name != trashDirName {
				return true, fmt.Sprintf(" (%s)", quoteName(name))
			}
			return true, ""
		}
	}
	return false, ""
}

// errNoSource is the answer for a record that cannot say what to call the object. The hint
// is only offered when --to was not given, because telling a user who wrote --to to write
// --to is not an answer.
func errNoSource(o *options) error {
	if o.value("--to") {
		return errors.New("record has no source path")
	}
	return errors.New("record has no source path (use --to)")
}

// restoredName is FR-53's answer to an occupied destination: <name>.restored-<N>. The limit
// is the one the object was named under in the basket to begin with, so a restored name
// never becomes longer than the name the filesystem already accepted.
func restoredName(base string, n int) (string, bool) {
	suffix := fmt.Sprintf(".restored-%d", n)
	if len(base)+len(suffix) > defaultNameMax {
		return "", false
	}
	return base + suffix, true
}
