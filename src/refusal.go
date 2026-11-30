package main

import (
	"fmt"
	"syscall"
)

// The taxonomy of the errnos a move can fail with. It exists because one errno means two
// different things depending on the call that answered: the list of FR-8 was written for
// `rm`, whose only destructive call is unlink, and every errno of an unlink answers the
// question "was there anything here?". Our destructive call is renameat2, and two of its
// errnos answer a different question — "will this filesystem perform the operation at
// all?" — which is why they must not be read as the answer to the first one
// (FR-8, X-13, rev.16).

// refusedRenameReason is the X-13 text. It says which operation was refused and quotes the
// kernel's answer, and it does not guess why: EINVAL is renameat2's answer to a flag the
// filesystem does not implement, and it is also the answer of a filesystem that cannot
// represent a name (§8, the vfat row). Naming only the first reason would be a guess that
// reads as a fact; with the kernel's answer in parentheses the user can tell the two apart.
func refusedRenameReason(errno syscall.Errno) string {
	return fmt.Sprintf("filesystem refused the non-replacing rename (%s)", errnoReason(errno))
}

// refusedByTheFilesystem reports the rename failures that mean "this filesystem will not
// do the operation at all", as opposed to an answer about the name.
//
// EINVAL is renameat2(2)'s documented answer to a flag the filesystem does not implement.
// It cannot mean a collision here: on Linux 6.18.42 the VFS settles a taken name itself
// before the filesystem ever sees the flags (LOOKUP_EXCL → EEXIST, fs/namei.c:5283-5284 and
// fs/namei.c:1717-1720). The other documented sources of EINVAL are closed one by one:
//
//   - an unknown or conflicting flag — RENAME_NOREPLACE is the only flag we pass, and the
//     syscall-discipline test of that call allows no other;
//   - a `.`/`..` or filesystem-root operand — FR-6 and FR-23 refuse those before the move,
//     and the kernel would answer EBUSY to a source that is not an ordinary name anyway
//     (fs/namei.c:5301-5303);
//   - a source that is an ancestor of the destination (fs/namei.c:5346-5349) — the
//     destination is `<fs-root>/<trash>/<uid>`, and an operand that contains that path is
//     refused by FR-24, whatever the §6 override names the directory.
//
// What is left is a filesystem answering EINVAL because it cannot encode the name (§8,
// vfat) — not a refusal of the flag, which is why the text quotes the answer rather than
// naming the cause.
//
// EOPNOTSUPP is taken next to EINVAL because a filesystem reporting the refusal that way
// means the same thing. Nothing in the kernel does: the man page does not list it for
// renameat2, and the in-tree filesystems that refuse rename flags answer EINVAL — 9p
// (vfs_inode.c:871), nfs (dir.c:2725), orangefs (namei.c:379), ocfs2 (namei.c:1234),
// ecryptfs (inode.c:597), vboxsf (dir.c:399), fuse (dir.c:1117-1122), ceph (dir.c:1485),
// coda (dir.c:308), kernfs (dir.c:1305), all 6.18.42; overlayfs accepts the flag
// (dir.c:1130-1134). It costs
// one comparison to stay honest about an answer a filesystem is still allowed to give.
func refusedByTheFilesystem(errno syscall.Errno) bool {
	return errno == syscall.EINVAL || errno == syscall.EOPNOTSUPP
}

// refusedMoveError is the operand's answer to that refusal (X-13). The errno stays inside
// the error so errors.Is still finds it; only the text is added to.
//
// moveRefused is what keeps -f from swallowing it (FR-8, rev.16): a filesystem that cannot
// do a non-replacing rename is not a filesystem where the operand was missing, and silence
// here would report success over an object that never moved.
func refusedMoveError(arg string, errno syscall.Errno) *operandError {
	return &operandError{arg: arg, errno: errno, reason: refusedRenameReason(errno), moveRefused: true}
}

// renameVerdict is what the move loop does with a rename that failed: try the next suffix,
// or stop and report this error. It is a function rather than a few lines in the loop
// because no filesystem here refuses the flag, so the loop cannot be entered with these
// errnos from a test. Inside here the whole decision is a table a test can walk — including
// the promise that a refusal never falls through to the next suffix, which is what a stray
// `continue` in the loop would break and what AC-27's live half will re-check on stage 4.
//
// EEXIST and ENOTEMPTY are answers about the name: someone claimed it between the probe and
// the rename, and the next suffix is the answer, not an error. The two errnos of a refusal
// get the X-13 text and the mark that -f must not hide them. Everything else keeps its
// errno and the kernel's reason as it is.
func renameVerdict(arg string, rerr error) (retry bool, failure error) {
	switch errno := errnoOf(rerr); {
	case errno == syscall.EEXIST || errno == syscall.ENOTEMPTY:
		return true, nil
	case refusedByTheFilesystem(errno):
		return false, refusedMoveError(arg, errno)
	default:
		return false, &operandError{arg: arg, errno: errno}
	}
}
