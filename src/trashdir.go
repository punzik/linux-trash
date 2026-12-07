package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// The per-filesystem trash directory: discovery, creation and the safety checks
// (FR-25..FR-28). Everything below the `.trash` component is done through
// directory file descriptors (FR-27): no chdir, no path that a symbolic link
// inside the basket could redirect, and no name resolved twice — the mode and
// ownership checks and the operation that follows them refer to the same object.
//
// The directory names and modes come from FR-25 and are applied explicitly with
// mkdirat + fchmod: the umask of the calling process must not be able to weaken a
// basket that another user relies on.
//
// vfat/exfat caveat, deliberate rather than missed: on those filesystems the mode
// bits come from the mount options, so the sticky bit cannot be set and the mode
// checks of FR-26 can disagree with what the filesystem is able to store. A basket
// on such a file system is reported through stickyUnsupported, which the move engine
// prints once as the §8 warning; the checks still run, because refusing to lie about
// an unsafe basket outranks supporting one more filesystem (FR-25, NFR-4).
//
// The asymmetry between the two directories is FR-25 versus FR-26, not an oversight:
// a `.trash` we own that is narrower than 1777 is widened, because FR-25 states the
// mode the shared directory must have and it is shared with users who cannot chmod
// it themselves; a `<uid>` directory at the wrong mode is refused, because FR-26
// lists exactly that check and it belongs to the owner alone to fix.

// trashDirName is the per-filesystem trash directory name (FR-25), overridable
// through TRASH_DIRNAME (§6). The override exists for tests of the discovery
// logic on a filesystem that already has a real `.trash`; the default — and
// therefore normal behaviour — is the constant.
const trashDirName = ".trash"

// indexName is the per-user metadata journal inside <trash>/<uid>/ (FR-40).
const indexName = "index.jsonl"

// Directory modes (FR-25). They are applied explicitly with mkdirat+fchmod so the
// process umask cannot weaken them.
const (
	trashRootMode = 0o1777 // <fs-root>/.trash: shared, sticky
	perUserMode   = 0o0700 // <fs-root>/.trash/<uid>
	indexFileMode = 0o0600 // <fs-root>/.trash/<uid>/index.jsonl
)

// trashDirNameFromEnv resolves the §6 override. An empty or unset value means the
// constant: "off by default" is what a test asserts, so a stray environment must not
// silently move the basket somewhere else.
//
// The value is a *directory component* and is checked as one before it ever reaches
// mkdirat or fchmod. Unchecked, TRASH_DIRNAME="." made the file system root 1777,
// ".." did the same to the root's parent, and an absolute value applied both to the
// directory it named while no basket was created under the root at all. README §6
// promises a malformed value to be an error rather than a fallback, and NFR-3 says
// the same about any path handed to the program (M-2).
func trashDirNameFromEnv() (string, error) {
	name := os.Getenv(trashDirNameVar)
	if name == "" {
		return trashDirName, nil
	}
	if name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return "", fmt.Errorf("%s=%q is not a directory name", trashDirNameVar, name)
	}
	return name, nil
}

// trashDirNameVar and trashUIDVar are the §6 test hooks. They are constants here
// and read only through the two functions below, so "the program behaves as if
// neither variable existed" is a property a test can assert.
const (
	trashDirNameVar = "TRASH_DIRNAME"
	trashUIDVar     = "TRASH_FORCE_UID"
)

// trashUID returns the uid whose *name* the per-user subdirectory gets. It is a test
// hook (§6) and nothing more: FR-26 always compares ownership against the real uid,
// so forcing a uid cannot open somebody else's basket — it makes the program create
// and use a directory named after another uid, owned by us. A value that is not a
// non-negative integer is an error rather than a silent fallback: a test that set the
// variable and got some other directory would be testing nothing.
//
// The first version passed the forced uid to the ownership checks, which made the
// hook refuse the very directory it had just created (m-1).
func trashUID() (int, error) {
	raw := os.Getenv(trashUIDVar)
	if raw == "" {
		return os.Getuid(), nil
	}
	uid, err := strconv.Atoi(raw)
	if err != nil || uid < 0 {
		return 0, fmt.Errorf("%s=%q is not a uid", trashUIDVar, raw)
	}
	return uid, nil
}

// trashDirs is the engine's open handle to one filesystem's basket. The
// descriptors are the API: a path would have to be checked and re-checked, and
// between those two checks a replaced component is a different directory (NFR-3).
type trashDirs struct {
	// fsRoot is the filesystem root the basket belongs to (FR-20).
	fsRoot string
	// trashPath and uidPath exist for the diagnostics: FR-26, FR-28 and the -v
	// output all name directories by path, while every operation uses a descriptor.
	trashPath string
	uidPath   string
	uid       int
	// owner is the real uid of the process and the only uid FR-26 compares against.
	// It is kept next to uid so the forced-uid hook cannot read as an ownership
	// claim (m-1).
	owner int
	// rootFD is <fsRoot>, trashFD is <fsRoot>/.trash, uidFD is the per-user
	// directory. Only uidFD is needed to move things; the others exist because
	// each was opened without O_NOFOLLOW's guarantee for the components above it,
	// and closing them is what releases the reference.
	rootFD  int
	trashFD int
	uidFD   int
	// absent is set only by openTrashDirsReadOnly: one of the two basket components is
	// not there, and for --dry-run that is the plan rather than a failure (FR-38).
	// uidFD stays -1, so nothing can probe names or rename into a directory that does
	// not exist, while trashPath and uidPath still name where the entry would go.
	absent bool
	// stickyUnsupported is the name of the filesystem when it cannot store
	// S_ISVTX, which the caller prints once as the §8 warning.
	stickyUnsupported string
	// createdTrash/createdUserDir: which components openTrashDirs made itself (D3-43);
	// only --init reads them, for its -v line.
	createdTrash   bool
	createdUserDir bool
}

// openTrashDirs returns the basket of fsRoot, creating whatever of it is missing
// (FR-25) and refusing anything unsafe (FR-26). fsRoot must be canonical: it came
// from fsRootOf, and a path with ".." in it would build a basket on some other
// filesystem than the operand is on.
func openTrashDirs(fsRoot string) (*trashDirs, error) {
	if err := checkCanonicalPath(fsRoot); err != nil {
		return nil, err
	}
	uid, err := trashUID()
	if err != nil {
		return nil, err
	}
	// The name comes from the hook, the ownership expectation from the process
	// (m-1): keeping the two apart in one variable is what made the hook useless.
	owner := os.Getuid()
	d := &trashDirs{fsRoot: fsRoot, uid: uid, owner: owner, rootFD: -1, trashFD: -1, uidFD: -1}
	defer func() {
		if d.uidFD < 0 {
			d.close()
		}
	}()

	d.rootFD, err = openatDir(atFDCWD, fsRoot, true)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %w", quoteName(fsRoot), err)
	}
	name, err := trashDirNameFromEnv()
	if err != nil {
		return nil, err
	}
	// joinOperandPath, not a bare concatenation: for the root of the filesystem the
	// concatenation gives "//.trash", and that string ends up in the user's messages
	// (FR-28, §8 promise "/.trash") and in the -v line. Leading "//" is
	// implementation-defined in POSIX, so it is not even the same path by the standard.
	d.trashPath = cleanMountPath(joinOperandPath(fsRoot, name))
	trashFD, err := ensureTrashDir(d.rootFD, name, d.trashPath, owner, &d.createdTrash)
	if err != nil {
		return nil, err
	}
	d.trashFD = trashFD

	uidName := strconv.Itoa(uid)
	d.uidPath = joinOperandPath(d.trashPath, uidName)
	uidFD, err := ensurePerUserDir(d.trashFD, uidName, d.uidPath, owner, &d.createdUserDir)
	if err != nil {
		return nil, err
	}
	d.uidFD = uidFD

	if magic, err := fstatfsType(d.trashFD); err == nil {
		if fsName, ok := stickyBitUnsupported(magic); ok {
			d.stickyUnsupported = fsName
		}
	}
	return d, nil
}

// close releases the descriptors. Called on every path that obtained at least one.
func (d *trashDirs) close() {
	for _, fd := range []int{d.uidFD, d.trashFD, d.rootFD} {
		if fd >= 0 {
			closeFD(fd)
		}
	}
	d.uidFD, d.trashFD, d.rootFD = -1, -1, -1
}

// destination names the directory an entry would really be created in: <trash>/<uid> when
// it is there, and otherwise the nearest ancestor that is - `.trash`, or the filesystem
// root when there is no basket at all.
//
// A --dry-run has to ask *that* directory for its device and for its name limit. `.trash`
// can itself be a mount point on another device, and the per-user directory the real run
// would create there would live inside the mount, not on the operand's filesystem: the
// refusal of FR-21 and the limit of FR-31 both belong to the mount, and a plan that read
// them from the operand's root would promise a move the real run refuses (FR-21, FR-31,
// FR-38; the 2e review, finding 1).
func (d *trashDirs) destination() (int, string) {
	switch {
	case d.uidFD >= 0:
		return d.uidFD, d.uidPath
	case d.trashFD >= 0:
		return d.trashFD, d.trashPath
	default:
		return d.rootFD, d.fsRoot
	}
}

// dirAbsent is what lookUpDir reports for a component that does not exist. It is not
// an error value: for --dry-run a missing basket is an answer (FR-38).
const dirAbsent = -1

// lookUpDir is ensureDir with the creating half taken out: it returns a descriptor for
// name under dirFD, or dirAbsent when the name is not there.
//
// Both checks of ensureDir stay. The name is inspected with lstat semantics and
// checked, then opened without following and *that* object is checked again, so a
// --dry-run reports the same FR-26 refusal the real run would have reported instead of
// planning into an unsafe basket (rev.27). What is gone is mkdirat and fchmod: AC-25
// measures dry-run with `find -newer`, and inspecting a basket that does not exist yet
// by creating it would fail the very check it is there to pass.
func lookUpDir(dirFD int, name, displayPath string, check func(string, syscall.Stat_t) error) (int, error) {
	st, err := fstatAt(dirFD, name)
	switch {
	case err == nil:
		if err := check(displayPath, st); err != nil {
			return dirAbsent, err
		}
	case err == syscall.ENOENT:
		return dirAbsent, nil
	default:
		return dirAbsent, fmt.Errorf("cannot read %s: %w", quoteName(displayPath), err)
	}
	fd, err := openatDir(dirFD, name, true)
	if err != nil {
		return dirAbsent, fmt.Errorf("cannot open %s: %w", quoteName(displayPath), err)
	}
	opened, err := fstatFD(fd)
	if err != nil {
		closeFD(fd)
		return dirAbsent, fmt.Errorf("cannot read %s: %w", quoteName(displayPath), err)
	}
	if err := check(displayPath, opened); err != nil {
		closeFD(fd)
		return dirAbsent, err
	}
	return fd, nil
}

// openTrashDirsReadOnly is the --dry-run half of openTrashDirs (FR-38, rev.27). The
// checks of FR-26 run against whatever of the basket already exists, and nothing is
// created: a run that reports what would move must not itself move or make anything.
//
// A missing component is the answer, not a failure - dirs.absent says so, and the
// caller plans without probing for collisions, because where there is no basket there
// is also nothing to collide with. That is the whole reason dry-run gets its own
// opener: sharing openTrashDirs would have meant sharing its mkdir.
func openTrashDirsReadOnly(fsRoot string) (*trashDirs, error) {
	if err := checkCanonicalPath(fsRoot); err != nil {
		return nil, err
	}
	uid, err := trashUID()
	if err != nil {
		return nil, err
	}
	owner := os.Getuid()
	d := &trashDirs{fsRoot: fsRoot, uid: uid, owner: owner, rootFD: -1, trashFD: -1, uidFD: -1}
	defer func() {
		if err != nil {
			d.close()
		}
	}()

	d.rootFD, err = openatDir(atFDCWD, fsRoot, true)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %w", quoteName(fsRoot), err)
	}
	name, err := trashDirNameFromEnv()
	if err != nil {
		return nil, err
	}
	// Both paths are computed before anything is looked up: when a component turns out
	// to be missing, the plan still has to name the place the entry would have gone to,
	// and that is the whole answer a dry run prints (FR-38).
	uidName := strconv.Itoa(uid)
	d.trashPath = cleanMountPath(joinOperandPath(fsRoot, name))
	d.uidPath = joinOperandPath(d.trashPath, uidName)
	trashFD, err := lookUpDir(d.rootFD, name, d.trashPath,
		func(path string, st syscall.Stat_t) error { return checkTrashRootStat(path, st, owner) })
	if err != nil {
		return nil, err
	}
	if trashFD == dirAbsent {
		d.absent = true
		return d, nil
	}
	d.trashFD = trashFD

	uidFD, err := lookUpDir(d.trashFD, uidName, d.uidPath,
		func(path string, st syscall.Stat_t) error { return checkPerUserStat(path, st, owner) })
	if err != nil {
		return nil, err
	}
	if uidFD == dirAbsent {
		d.absent = true
		return d, nil
	}
	d.uidFD = uidFD

	// The sticky warning is a property of the filesystem, and reading it is a read:
	// the same §8 warning a real run would print, so dry-run does not promise a move
	// that the real run would refuse to make silently.
	if magic, err := fstatfsType(d.trashFD); err == nil {
		if fsName, ok := stickyBitUnsupported(magic); ok {
			d.stickyUnsupported = fsName
		}
	}
	return d, nil
}

// ensureDir returns a descriptor for name under dirFD, creating it with createMode
// when it is missing and refusing anything the check rejects.
//
// The order is deliberate. The name is inspected with lstat semantics, checked,
// then opened *without following links*, and the opened object is checked again:
// the first check gives the FR-26 message for a symlink or a plain file, the
// second one is about the object the descriptor really refers to. Skipping the
// first would report "too many levels of symbolic links" where the specification
// promises the FR-26 diagnostic; skipping the second would leave a window in which
// the component between the two calls is replaced by something else (NFR-3).
// created, when not nil, is set only when mkdirat made the directory itself (D3-43):
// a stat before races the create, and an EEXIST after it means another process won
// that race, so -v must not claim the directory.
func ensureDir(dirFD int, name, displayPath string, createMode uint32, check func(string, syscall.Stat_t) error,
	creationFailure func(error) error, created *bool) (int, error) {
	st, err := fstatAt(dirFD, name)
	switch {
	case err == nil:
		if err := check(displayPath, st); err != nil {
			return -1, err
		}
	case err == syscall.ENOENT:
		mkErr := mkdiratMode(dirFD, name, createMode)
		if mkErr != nil && mkErr != syscall.EEXIST {
			if creationFailure != nil {
				return -1, creationFailure(mkErr)
			}
			return -1, fmt.Errorf("cannot create %s: %v", quoteName(displayPath), mkErr)
		}
		if created != nil && mkErr == nil {
			*created = true
		}
	default:
		return -1, fmt.Errorf("cannot read %s: %w", quoteName(displayPath), err)
	}
	fd, err := openatDir(dirFD, name, true)
	if err != nil {
		return -1, fmt.Errorf("cannot open %s: %w", quoteName(displayPath), err)
	}
	opened, err := fstatFD(fd)
	if err != nil {
		closeFD(fd)
		return -1, fmt.Errorf("cannot read %s: %w", quoteName(displayPath), err)
	}
	if err := check(displayPath, opened); err != nil {
		closeFD(fd)
		return -1, err
	}
	// The mode is set after the checks, on the descriptor that was checked: mkdir
	// applied the umask, and a basket cannot inherit whatever umask the first caller
	// had (FR-25). EPERM is tolerated because on a filesystem without Unix permissions
	// the mode is a mount option; the §8 warning is the honest report there.
	if chmodErr := fchmodFD(fd, createMode); chmodErr != nil && chmodErr != syscall.EPERM {
		closeFD(fd)
		return -1, fmt.Errorf("cannot set mode %o on %s: %w", createMode, quoteName(displayPath), chmodErr)
	}
	return fd, nil
}

func ensureTrashDir(rootFD int, name, displayPath string, owner int, created *bool) (int, error) {
	return ensureDir(rootFD, name, displayPath, trashRootMode,
		func(path string, st syscall.Stat_t) error { return checkTrashRootStat(path, st, owner) },
		func(err error) error { return trashCreateError(displayPath, err, owner) }, created)
}

// ensurePerUserDir returns a descriptor for <trash>/<uid>, creating it when it is
// missing (FR-25, FR-26).
func ensurePerUserDir(trashFD int, name, displayPath string, owner int, created *bool) (int, error) {
	return ensureDir(trashFD, name, displayPath, perUserMode,
		func(path string, st syscall.Stat_t) error { return checkPerUserStat(path, st, owner) }, nil, created)
}

// checkTrashRootStat is FR-26 for the shared directory: a real directory, not a
// symbolic link, owned by root or by us, and not world-writable unless the sticky
// bit stops other users from deleting each other's entries.
func checkTrashRootStat(path string, st syscall.Stat_t, owner int) error {
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
	case syscall.S_IFLNK:
		return unsafeTrashDirError(path, "it is a symbolic link")
	default:
		return unsafeTrashDirError(path, "it is not a directory")
	}
	if st.Uid != 0 && int(st.Uid) != owner {
		return unsafeTrashDirError(path, fmt.Sprintf("owner is uid %d", st.Uid))
	}
	if st.Mode&0o002 != 0 && st.Mode&syscall.S_ISVTX == 0 {
		return unsafeTrashDirError(path, "it is world-writable without the sticky bit")
	}
	return nil
}

// checkPerUserStat is FR-26 for <trash>/<uid>: ours alone, and 0700 alone.
func checkPerUserStat(path string, st syscall.Stat_t, owner int) error {
	if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return unsafeTrashDirError(path, "it is a symbolic link")
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return unsafeTrashDirError(path, "it is not a directory")
	}
	if int(st.Uid) != owner {
		return unsafeTrashDirError(path, fmt.Sprintf("owner is uid %d", st.Uid))
	}
	if st.Mode&0o777 != perUserMode {
		return unsafeTrashDirError(path, fmt.Sprintf("mode is %o, want %o", st.Mode&0o777, perUserMode))
	}
	return nil
}

// unsafeTrashDirError is the FR-26 message. The reason is appended after the
// fixed text: the message a user searches for stays exactly as specified, and the
// detail that tells them which check failed is still there.
func unsafeTrashDirError(path, reason string) error {
	return fmt.Errorf("unsafe trash directory %s: unexpected owner or mode (%s)", quoteName(path), reason)
}

// trashCreateError is FR-28: a basket that cannot be created in the root of a
// filesystem owned by root comes with the command that would fix it.
//
// The hint is printed only where `--init` would actually help — the permission
// family — because §8 ties the message to "permission denied", and telling a user
// to run something as root over ENOSPC or EDQUOT sends them to the wrong problem.
// The plain half of the message is unchanged for every cause (FR-6: the OS reason is
// always the last thing the user reads).
func trashCreateError(path string, cause error, owner int) error {
	if owner != 0 && (cause == syscall.EACCES || cause == syscall.EPERM || cause == syscall.EROFS) {
		// syscall.Errno formats as the lowercase kernel reason ("permission denied"),
		// which is what the FR-28 message asks for.
		// The root is printed raw, not through quoteName: §8 fixes this message with
		// an unquoted path ("trash --init /"), and the path here is a file system root,
		// which in practice is a mount point without spaces. A root that does need
		// quoting shows the raw bytes, so the user copies the path and quotes it
		// themselves; recorded as a message limitation in docs/stage1.md.
		return fmt.Errorf("cannot create %s: %v (create it as root: trash --init %s)",
			quoteName(path), cause, dirForInitHint(path))
	}
	return fmt.Errorf("cannot create %s: %w", quoteName(path), cause)
}

// dirForInitHint drops the ".trash" component from the path in the hint, so the
// suggestion is "trash --init /" for "/.trash" and not "trash --init /.trash"
// (FR-28).
func dirForInitHint(path string) string {
	i := len(path)
	for i > 1 && path[i-1] == '/' {
		i--
	}
	if j := lastSlash(path[:i]); j >= 0 {
		if j == 0 {
			return "/"
		}
		return path[:j]
	}
	return "/"
}

func lastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}
