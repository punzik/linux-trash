//go:build linux && !amd64 && !arm64

package main

// The port is defined for linux/amd64 and linux/arm64 only (NFR-5). Both numbers
// are 0, which the primitives refuse to issue: 0 is a valid syscall number on
// every architecture, so guessing here would mean calling something unrelated.
const (
	sysRenameat2 = 0
	sysFstatAt   = 0
)
