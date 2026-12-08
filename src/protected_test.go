package main

// FR-13's decision, told apart from its two inputs (stage 5, dev/stage5.md 5b).
//
// The rule has two halves: an object is write-protected when W_OK answers EACCES, and root is
// never told that anything is. Pinning the second through `writeProtected` is impossible on a
// machine where root can write everything — the gate container and an ordinary host both answer
// W_OK to root on a read-only file, so a build with the exemption deleted would still pass. The
// decision is therefore a function of the two facts, and this is its table.

import (
	"syscall"
	"testing"
)

func TestWriteProtectionIsRootsExemptionAndTheErrno(t *testing.T) {
	for _, tc := range []struct {
		name string
		root bool
		err  error
		want bool
	}{
		// The errno half: EACCES is "you cannot write this", every other answer is not.
		{name: "a caller that may not write", err: syscall.EACCES, want: true},
		{name: "a read-only filesystem", err: syscall.EROFS},
		{name: "a caller that may write", err: nil},
		// The root half, which no filesystem can demonstrate here: as root the answer is "not
		// protected" even where W_OK said otherwise.
		{name: "root with EACCES", root: true, err: syscall.EACCES},
		{name: "root without an error", root: true, err: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := protectedFrom(tc.root, tc.err); got != tc.want {
				t.Errorf("protectedFrom(root=%v, err=%v) = %v, want %v", tc.root, tc.err, got, tc.want)
			}
		})
	}
}
