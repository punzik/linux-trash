package main

import (
	"encoding/binary"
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
// Everything here works on the operandRef that checkOperand produced: the same
// directory descriptor that answered the lstat answers the rename, so the object that
// was checked is the object that moves (NFR-3, FR-27). Nothing in this file resolves a
// path again, and nothing here copies: the only move is a rename into the basket of
// the operand's own filesystem (FR-30).
//
// The journal is opened per operand and held across the rename, so one operand's
// staged and trashed records are written under one flock (FR-43). It is deliberately
// not held for the whole run: an interactive session must not make every other
// instance of the program wait on it.

// objectTypeName is the type field of the journal (FR-41). The set is closed: a mode
// that maps to none of these must not be described as something it is not.
func objectTypeName(mode uint32) string {
	switch mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		return "dir"
	case syscall.S_IFREG:
		return "file"
	case syscall.S_IFLNK:
		return "symlink"
	case syscall.S_IFIFO:
		return "fifo"
	case syscall.S_IFSOCK:
		return "socket"
	case syscall.S_IFCHR:
		return "chardev"
	case syscall.S_IFBLK:
		return "blockdev"
	}
	return "unknown"
}

// classifyOperand is FR-9: which objects move without further ado, and which are
// refused because of the flags the user gave.
//
// Only a directory needs a decision. A symbolic link, a fifo, a socket or a device
// node moves as itself (FR-33) and needs no flag, exactly as rm needs none to remove
// one. The emptiness probe below is the only directory read the engine does, and -r
// never reaches it: the whole subtree moves with one rename (FR-35), which is also
// what AC-15 measures with strace -c.
func classifyOperand(ref *operandRef, recursive, dir bool) error {
	if ref.st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return nil
	}
	if recursive {
		return nil
	}
	if !dir {
		return &operandError{arg: ref.arg, errno: syscall.EISDIR}
	}
	empty, err := dirIsEmpty(ref.dirFD, ref.name)
	if err != nil {
		return &operandError{arg: ref.arg, errno: errnoOf(err)}
	}
	if !empty {
		// ENOTEMPTY's strerror is "Directory not empty", which is the text FR-9 asks
		// for: the kernel wording is reused instead of typed here, for the same reason
		// the messages of FR-6 print errno.Error().
		return &operandError{arg: ref.arg, errno: syscall.ENOTEMPTY}
	}
	return nil
}

// dirIsEmpty reports whether the directory has no entries other than "." and "..".
//
// rm -d gets this answer from rmdir's ENOTEMPTY; this program never removes a
// directory, so it has to look. The read is directory-relative and refuses a symbolic
// link (FR-27), and it uses the descriptor the checks already hold.
//
// A directory whose contents cannot be read is refused, with the errno of the read
// (EACCES for a mode 000 directory). That is a difference from `rm -d`, which moves the
// directory without ever asking whether it is empty, and it is recorded as X-12: the
// promise of `-d` is "empty", the kernel does not check emptiness on a rename, so
// answering "empty" without reading would move a full directory under the name of an
// empty one.
func dirIsEmpty(dirFD int, name string) (bool, error) {
	fd, err := openatDir(dirFD, name, true)
	if err != nil {
		return false, err
	}
	defer closeFD(fd)

	buf := make([]byte, 4096)
	for {
		n, err := syscall.Getdents(fd, buf)
		if err != nil {
			return false, err
		}
		if n == 0 {
			return true, nil
		}
		if _, entries := scanDirents(buf[:n]); entries > 0 {
			return false, nil
		}
	}
}

// linux_dirent64 field offsets (include/uapi/linux/types.h), pinned against the
// standard library's mirror of the same struct by
// TestDirentLayoutMatchesTheKernelMirror. The name starts right after the type byte.
//
// The layout is the one the kernel fills for getdents64, and syscall.Getdents issues
// SYS_GETDENTS64 on every port this project builds for (amd64, arm64, riscv64 — each
// has its own zsyscall file, and all three call SYS_GETDENTS64), so the offsets below
// describe what the buffer actually holds on all of them. The old getdents, which
// would need a different layout, is not reachable through this wrapper.
const (
	dirent64Reclen = 16
	dirent64Type   = 18
	dirent64Name   = 19
)

// scanDirents walks one getdents buffer and counts the entries that mean "this
// directory has something in it": every entry except "." and "..".
//
// The "." decision is made on the name, not on the inode or on d_type: DT_DIR is what
// "." and ".." report, but a filesystem that does not know a type reports DT_UNKNOWN,
// and a name-based rule is the only one that does not depend on what the filesystem
// chose to fill in. A directory holding only "." and ".." is empty, which is the same
// thing the kernel means by "directory not empty".
func scanDirents(buf []byte) (rest []byte, entries int) {
	rest = buf
	for len(rest) > 0 {
		if len(rest) < dirent64Name {
			// A record shorter than its fixed part cannot be interpreted. Counting it
			// is the only answer that cannot call a non-empty directory empty.
			return nil, entries + 1
		}
		reclen := int(binary.LittleEndian.Uint16(rest[dirent64Reclen:]))
		if reclen <= dirent64Name {
			// Not a dirent stream this code understands: stop and report what was
			// counted, counting the unreadable record as an entry. The kernel pads
			// records to 8 bytes, so reaching this needs a broken or hostile
			// filesystem, and "not empty" is the safe answer.
			return nil, entries + 1
		}
		if reclen > len(rest) {
			reclen = len(rest)
		}
		if !isDotEntry(rest[dirent64Name:reclen]) {
			entries++
		}
		rest = rest[reclen:]
	}
	return rest, entries
}

// isDotEntry reports whether a dirent name is "." or ".." (a dirent name is NUL
// padded, so the padding is dropped first).
func isDotEntry(name []byte) bool {
	n := len(name)
	for n > 0 && name[n-1] == 0 {
		n--
	}
	if n == 1 {
		return name[0] == '.'
	}
	return n == 2 && name[0] == '.' && name[1] == '.'
}

// The engine below owns one thing: turning a checked operand into an entry of the
// basket, with the journal written on both sides of the rename (FR-42). Every
// decision that could destroy something is taken here, in one place, in this order:
//
//   1. the checks of substage 1c1 (checkOperand);
//   2. FR-9: does this kind of object move with these flags;
//   3. FR-13: would a question be needed here;
//   4. the basket of the operand's own filesystem, with the mode and ownership checks
//      of FR-25/FR-26 and the name limit of the *destination* filesystem (FR-31) —
//      this is the first step that may create anything;
//   5. the device of that basket against the device of the object (FR-21) — the root
//      passed the same comparison in the checks, but ".trash" itself can be a mount
//      point, and the only destination that matters is the one the rename will use;
//   6. a name, then the staged record, then the rename, then the trashed record.
//
// Nothing between 1 and 5 writes to the operand or to the filesystem. Steps 1, 2, 3 and
// 5 are refusals, and a refusal leaves the tree exactly as it was, without a trash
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
}

func newRunState(o *options, stdin io.Reader, stdout, stderr io.Writer) *runState {
	return &runState{
		o:       o,
		stdout:  stdout,
		stderr:  stderr,
		prompt:  newPrompter(o, stdin, stderr),
		view:    newFSView(),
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
	dirs, err := openTrashDirs(fsRoot)
	if err != nil {
		return nil, err
	}
	nameLen, err := statfsNameLen(dirs.uidPath)
	if err != nil {
		dirs.close()
		return nil, fmt.Errorf("cannot read the name limit of %s: %w", quoteName(dirs.uidPath), err)
	}
	nameMax, err := nameLimitFrom(nameLen)
	if err != nil {
		dirs.close()
		return nil, fmt.Errorf("%s: %w", quoteName(dirs.uidPath), err)
	}
	b := &runBasket{dirs: dirs, nameMax: nameMax}
	s.baskets[fsRoot] = b
	return b, nil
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
	basketSt, err := fstatFD(b.dirs.uidFD)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", quoteName(b.dirs.uidPath), err)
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
		// The same descriptor the checks used, so this rename moves the object
		// that was checked (NFR-3).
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
		// FR-42: the failure is recorded with the reason, so the journal explains the
		// staged record instead of leaving it dangling.
		if ferr := journal.journalFailed(staged, rerr); ferr != nil {
			// The operand's own reason stays the headline; the journal problem is
			// named next to it, because a staged record left behind is work for
			// --fsck and the user must know it exists. The composition is
			// journalFailureError, whose rule is tested in refusal_test.go.
			return "", journalFailureError(failure, ferr)
		}
		return "", failure
	}
}

// record is the FR-41 record of one operand. The identity values come from the lstat
// the checks took, so the journal describes the object that was moved rather than
// whatever is at the same path by the time the journal is written.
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
