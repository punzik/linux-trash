package main

import (
	"errors"
	"fmt"
	"io"
	"syscall"
	"time"
)

// The move engine: what may move (FR-9), what it is called in the basket (FR-31,
// FR-32), and the two-phase journal plus the one rename that perform it (FR-30,
// FR-42).
//
// The rename uses the same parent descriptor as the checks and rechecks the
// name against the pinned source inode (FR-30). Linux cannot make that check
// atomic with renameat2: the last component can still change between the two.
// The only move is a rename into the basket of the operand's own filesystem.
//
// The journal is opened per operand and held across the rename, so one operand's
// staged and trashed records are written under one flock (FR-43). It is deliberately
// not held for the whole run: an interactive session must not make every other
// instance of the program wait on it.

// The engine below owns one thing: turning a checked operand into an entry of the
// basket, with the journal written on both sides of the rename (FR-42). Every
// decision that could destroy something is taken here, in one place, in this order:
//
//   1. the checks of substage 1c1 (checkOperand), which also pin the checked inode;
//   2. FR-9: does this kind of object move with these flags;
//   3. FR-13: would a question be needed here;
//   4. FR-30: does the source name still name the pinned inode — asked here, after the
//      question, and again before every rename attempt below;
//   5. the basket of the operand's own filesystem, with the mode and ownership checks
//      of FR-25/FR-26 and the name limit of the *destination* filesystem (FR-31) —
//      this is the first step that may create anything;
//   6. the device of that basket against the device of the object (FR-21) — the root
//      passed the same comparison in the checks, but ".trash" itself can be a mount
//      point, and the only destination that matters is the one the rename will use;
//   7. a name, then the staged record, then the rename, then the trashed record.
//
// Nothing between 1 and 6 writes to the operand or to the filesystem. Steps 1, 2, 3, 4 and
// 6 are refusals, and a refusal leaves the tree exactly as it was, without a trash
// directory that nothing was ever moved into.

// runState is the operand loop shared state: the options, the outputs, one clock
// reading, and the baskets that have been opened so far.
type runState struct {
	o      *options
	stdout io.Writer
	stderr io.Writer
	view   *fsView
	// pol is what the operand checks consult. It is built once per run because two of its
	// fields are per-run facts rather than per-argument ones: the identity of '/' that
	// FR-4 compares operands against, and the -r that both FR-4 protections require.
	pol checkPolicy
	// prompt is the question channel of FR-12/FR-13 for this run. It belongs to the
	// state because the answers arrive through one stream: the buffered reader that asks
	// about the second operand has to be the one that asked about the first, or an
	// answer typed as "y\ny\n" would be read twice from the same position.
	prompt *prompter
	// stopped is the FR-37 check between operands. nil means "never", which is what
	// every caller that does not install a signal handler wants.
	stopped stoppedFunc

	// stamp is read once per run so that the timestamp of FR-31 and the utc field of
	// FR-41 agree for every operand of one invocation.
	stamp time.Time

	// guessedNameLimit remembers that --dry-run already said it is planning with an
	// assumed name limit. The limit decides the truncation of FR-31, so a plan built on
	// an estimate deserves one sentence - and one sentence only, not one per operand
	// (FR-38, rev.27).
	guessedNameLimit bool

	baskets map[string]*runBasket
}

// runBasket is the per-user trash directory of one filesystem, plus what the engine
// has to know about the filesystem it lives on.
type runBasket struct {
	dirs *trashDirs
	// nameMax is f_namelen of the destination filesystem (FR-31): the limit that
	// decides truncation is the limit of the filesystem the name will be written to.
	nameMax int
	// warnedSticky makes the §8 sticky warning appear once per filesystem rather
	// than once per operand.
	warnedSticky bool
	// claimed is what --dry-run has already planned into this basket (FR-38). The real
	// run puts the earlier operand there, so a later one with the same base name finds
	// the name taken; a plan that probed only the disk would name the same path twice.
	// Nil for every run that moves.
	claimed map[string]bool
}

func newRunState(o *options, stdin io.Reader, stdout, stderr io.Writer) *runState {
	return &runState{
		o:       o,
		stdout:  stdout,
		stderr:  stderr,
		prompt:  newPrompter(o, stdin, stderr),
		view:    newFSView(stderr),
		stamp:   trashTime(),
		baskets: map[string]*runBasket{},
		pol: checkPolicy{
			allowMounted:  o.allowMountedSubtrees,
			oneFileSystem: o.oneFileSystem,
			recursive:     o.recursive,
			preserveAll:   o.preserveRootAll,
		},
	}
}

// close releases the descriptors of every basket that was opened.
func (s *runState) close() {
	for root, b := range s.baskets {
		b.dirs.close()
		delete(s.baskets, root)
	}
}

// basketFor returns the basket of an already canonical filesystem root (FR-19: one
// basket per filesystem, so a run that touches several filesystems gets several, and
// FR-25/FR-26 run for each of them once).
func (s *runState) basketFor(fsRoot string) (*runBasket, error) {
	if b, ok := s.baskets[fsRoot]; ok {
		return b, nil
	}
	opener := openTrashDirs
	if s.o.dryRun {
		// FR-38: a dry run looks at the basket, it does not make one.
		opener = openTrashDirsReadOnly
	}
	dirs, err := opener(fsRoot)
	if err != nil {
		return nil, err
	}
	nameMax, err := s.nameLimitOf(dirs)
	if err != nil {
		dirs.close()
		return nil, err
	}
	b := &runBasket{dirs: dirs, nameMax: nameMax}
	s.baskets[fsRoot] = b
	return b, nil
}

// nameLimitOf is the FR-31 limit of the destination. With a basket it is statfs of
// <trash>/<uid>, the directory the name will be written to. Without one - --dry-run on
// a filesystem nobody has trashed to yet - it is statfs of the filesystem root, because
// that is the filesystem the basket would have been created on, and reading either is
// all the answer needs. Only when even that read fails does dry-run assume 255, the
// limit every mainstream Linux filesystem honours, and it says so once per run: the
// planned name depends on the number, so the user has to know it was an estimate
// (FR-38, rev.27). A real run has no such fallback: it is about to write the name, and
// a limit it cannot read is a reason to stop rather than to guess.
func (s *runState) nameLimitOf(dirs *trashDirs) (int, error) {
	// The destination's own filesystem answers, whatever of the destination exists yet
	// (see trashDirs.destination): reading the limit from the operand's root would be a
	// second guess on top of the first one (FR-31, FR-38).
	_, source := dirs.destination()
	nameLen, err := statfsNameLen(source)
	if err != nil {
		if !s.o.dryRun {
			return 0, fmt.Errorf("cannot read the name limit of %s: %w", quoteName(source), err)
		}
		if !s.guessedNameLimit {
			s.guessedNameLimit = true
			diagf(s.stderr, "warning: --dry-run: the name limit of %s cannot be read (%v), assuming %d",
				quoteName(source), err, defaultNameMax)
		}
		return defaultNameMax, nil
	}
	nameMax, err := nameLimitFrom(nameLen)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", quoteName(source), err)
	}
	return nameMax, nil
}

// moveOperand performs one operand and returns the path the object has now. The error
// it returns is either an *operandError, which the caller prints as "cannot move", or
// a program-level failure that carries its own wording. errDeclined is neither: it is
// the answer "no", which FR-13 defines as not being an error.
func (s *runState) moveOperand(arg string) (string, error) {
	ref, err := checkOperand(arg, s.view, s.pol)
	if err != nil {
		return "", err
	}
	defer ref.close()

	// FR-9 and FR-13 are answered before the destination is touched. A refusal is a
	// refusal: it must not leave a `<root>/.trash/<uid>` pair behind on a filesystem
	// where nothing has been moved yet (1c1 made the same promise about reads, and
	// `trash dir` without -r|-d is the ordinary way to hit this). The question sits here
	// for the same reason: "no" must not create a basket either.
	if err := classifyOperand(&ref, s.o.recursive, s.o.removeEmptyDirectories); err != nil {
		return "", err
	}
	asked, err := s.prompt.ask(&ref)
	if err != nil {
		return "", err
	}
	if !asked {
		return "", errDeclined
	}
	// The answer may have taken a while, and the tree is not frozen meanwhile.
	if err := ref.checkSource(); err != nil {
		return "", err
	}

	b, err := s.basketFor(ref.root.root)
	if err != nil {
		return "", err
	}
	if !b.warnedSticky && b.dirs.stickyUnsupported != "" {
		b.warnedSticky = true
		diagf(s.stderr, "warning: %s: filesystem %s does not support the sticky bit",
			quoteName(b.dirs.trashPath), quoteName(b.dirs.stickyUnsupported))
	}

	// FR-21 against the destination that will actually be used. The checks compared
	// the object with the device of the filesystem root; this one compares it with the
	// directory the rename will really enter, because `.trash` itself can be a mount
	// point. It is still a refusal before anything is written.
	//
	// Under --dry-run the destination may not exist yet, and that is not a reason to skip
	// the comparison: the nearest ancestor that does exist is the directory the real run
	// would have created <uid> inside, and when that ancestor is a mount on another
	// device the real run refuses there (FR-21, FR-38; the 2e review, finding 1).
	dstFD, dstPath := b.dirs.destination()
	basketSt, err := fstatFD(dstFD)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", quoteName(dstPath), err)
	}
	if basketSt.Dev != ref.st.Dev {
		return "", &operandError{arg: arg, reason: "cross-device trash destination"}
	}

	for _, m := range ref.travels {
		// FR-29 with --allow-mounted-subtrees: the risk was accepted, so say what
		// is travelling with the operand.
		diagf(s.stderr, "warning: %s will travel with %s",
			quoteName(m.mountPoint), quoteName(arg))
	}

	if s.o.dryRun {
		// FR-38 ends the operand here. The journal and the rename are the two writes a
		// move performs, and planOperand reaches neither, which is also why `-v` says
		// nothing below: a `trashed` line would report a move that did not happen.
		return s.planOperand(&ref, b)
	}

	name, err := s.moveToBasket(&ref, b)
	if err != nil {
		return "", err
	}
	dst := joinOperandPath(b.dirs.uidPath, name)
	if s.o.verbose {
		fmt.Fprintf(s.stdout, "trashed %s -> %s\n", quoteName(arg), quoteName(dst))
	}
	return dst, nil
}

// journalFailureError composes the error of a move that failed with the error of the index
// that could not explain it. The operand's failure stays the cause and the headline: `%w`,
// not `%s` — the errno of a refusal of the operation has to keep answering errors.Is after
// the journal complaint is appended (AC-27), and the text of the operand's failure has to
// stay in the message. The journal's own error is rendered as text: it explains the staged
// record left behind, and nothing branches on it.
func journalFailureError(opErr error, journalErr error) error {
	return fmt.Errorf("%w (and the index could not be updated: %s)", opErr, journalErr)
}

// checkSource refuses a name that no longer refers to the checked inode. fstatAt
// does not follow a final symlink, just like the open that pinned the operand. The
// name is never empty: a spelling of "/" has none, and FR-23 refuses it before the
// engine runs.
func (r *operandRef) checkSource() error {
	st, err := fstatAt(r.dirFD, r.name)
	if err != nil {
		return &operandError{arg: r.arg, errno: errnoOf(err)}
	}
	if st.Dev != r.st.Dev || st.Ino != r.st.Ino {
		return &operandError{arg: r.arg, reason: "source was replaced after it was checked"}
	}
	return nil
}

// moveToBasket picks the name and performs the two-phase move (FR-42). The journal is
// opened once and held across the rename: the staged record and the rename belong to
// one operation, and FR-43 puts both under the same lock.
func (s *runState) moveToBasket(ref *operandRef, b *runBasket) (string, error) {
	uidFD := b.dirs.uidFD
	journal, err := openIndex(uidFD, b.dirs.uid)
	if err != nil {
		return "", err
	}
	defer journal.close()

	base, err := trashName(ref.name, s.stamp, b.nameMax)
	if err != nil {
		return "", fmt.Errorf("%s: %w", quoteName(ref.arg), err)
	}

	for n := 0; ; n++ {
		name, ok := collisionName(base, n, b.nameMax)
		if !ok {
			return "", &operandError{arg: ref.arg,
				reason: fmt.Sprintf("no free name left in %s", quoteName(b.dirs.uidPath))}
		}
		// The name is probed, not claimed: the claim is the rename below, which
		// refuses an existing destination. A probe that finds the name taken moves
		// on to the next suffix, and a name that was never claimed never gets a
		// journal line (FR-32, FR-42).
		switch _, err := fstatAt(uidFD, name); {
		case err == nil:
			continue
		case errnoOf(err) != syscall.ENOENT:
			return "", &operandError{arg: ref.arg, errno: errnoOf(err)}
		}

		rec := s.record(ref, name)
		staged, err := journal.journalStaged(rec)
		if err != nil {
			// FR-43: without the journal the operation is not performed. Nothing
			// has been touched at this point.
			return "", err
		}
		// The journal lock and the staged fsync can both take time. Recheck
		// after them, on every attempt, as close to the rename as possible.
		if err := ref.checkSource(); err != nil {
			return "", recordMoveFailure(journal, staged, err, err)
		}
		rerr := renameNoReplace(ref.dirFD, ref.name, uidFD, name)
		if rerr == nil {
			if cerr := journal.journalCommitted(staged, stateTrashed); cerr != nil {
				// The object moved; the record is left staged, which is the state a
				// crash between the two phases leaves behind, and --fsck resolves
				// it (FR-42, FR-43). Say so: this is the one error where the user
				// must not conclude that nothing happened.
				return "", fmt.Errorf("moved %s to %s but the index could not be updated: %s"+
					" (the record stays staged; run trash --fsck)",
					quoteName(ref.arg), quoteName(joinOperandPath(b.dirs.uidPath, name)), cerr)
			}
			return name, nil
		}
		retry, failure := renameVerdict(ref.arg, rerr)
		if retry {
			// Someone else claimed the name between the probe and the rename. The
			// staged record of that attempt stays as it is: there is no object at
			// that name, so --fsck resolves it as a failed phase (FR-43). The next
			// suffix is the answer, not an error — and only for these errnos: a
			// refusal of the flag never reaches this line (X-13).
			continue
		}
		return "", recordMoveFailure(journal, staged, rerr, failure)
	}
}

// recordMoveFailure settles a staged record without hiding the operand's error (FR-42).
// The record's err field carries the bare reason, as every other state=error record
// does (the OS errno, or the sentence without the "cannot move 'x'" prefix that the
// user-facing message adds).
func recordMoveFailure(journal *indexJournal, staged indexRecord, cause, failure error) error {
	if err := journal.journalFailed(staged, journalCause(cause)); err != nil {
		return journalFailureError(failure, err)
	}
	return failure
}

// journalCause is the reason a record keeps: an errno stays an errno, and a refusal
// with its own wording loses only the quoting the message adds.
func journalCause(err error) error {
	var oe *operandError
	if errors.As(err, &oe) {
		if oe.reason != "" {
			return errors.New(oe.reason)
		}
		if oe.errno != 0 {
			return oe.errno
		}
	}
	return err
}

// record is the FR-41 record of one operand. Its identity comes from the checked
// inode, not from resolving the source name again.
func (s *runState) record(ref *operandRef, name string) indexRecord {
	st := ref.st
	return indexRecord{
		ID:    byteString(name),
		Src:   byteString(ref.path),
		UTC:   s.stamp.UTC().Format(time.RFC3339),
		UID:   int(st.Uid),
		GID:   int(st.Gid),
		Mode:  formatMode(st.Mode),
		Type:  objectTypeName(st.Mode),
		Size:  st.Size,
		Dev:   st.Dev,
		Ino:   st.Ino,
		Nlink: uint64(st.Nlink),
	}
}

// stopped reports whether the run must stop before the next operand (FR-37). It is a
// field rather than a call to a signal package so that the loop can be tested without
// sending a signal to the test process; main.go installs the real one.
type stoppedFunc func() bool

// hiddenByForce applies FR-8 to whatever a move returned: with -f the errors that mean
// "there was nothing there" are not errors at all, and the operand is skipped without a
// message and without an exit status of its own. The second result says whether the
// error was of the kind FR-8 can speak about at all; anything else (a journal failure,
// an unsafe basket) is never hidden.
func hiddenByForce(err error, o *options) (hidden bool, operand bool) {
	var oe *operandError
	if !errors.As(err, &oe) {
		return false, false
	}
	// FR-8 asks one question of the option set: is ignore_missing_files set? It is the
	// field itself and not a guess from the interactive mode, because the two are not
	// the same promise: -i takes ignore_missing_files back (rm.c:268-271, and FR-3 says
	// so), while --interactive=never leaves it alone. Reading the mode instead would
	// hide a missing operand for `--interactive=never missing` as though -f had been
	// given, which is the kind of silence this gate is not allowed to produce.
	return o.ignoreMissingFiles && oe.hiddenByForce(), true
}
