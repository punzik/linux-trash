//go:build linux && amd64

package main

import "syscall"

// Syscall numbers the syscall package does not export, for linux/amd64.
//
// A number that is unknown here must be 0, and the primitives turn 0 into ENOSYS:
// zero is itself a valid syscall number on every architecture (read on x86-64,
// io_setup on the asm-generic table), so an unknown number may never be issued.
//
// A wrong but valid number cannot cause damage either: the call fails or acts on
// a file descriptor the engine did not open, and no primitive here passes a path
// or a flag that could destroy data. TestSyscallNumbersMatchTheKernelDefinition pins
// these values on the architecture the tests run on.
const (
	// sysRenameat2 is SYS_renameat2 from asm/unistd_64.h.
	sysRenameat2 = 316
	// sysFstatAt is SYS_newfstatat, the lstat-style call used for the last
	// component of a path (FR-33). It is architecture specific: arm64 calls the
	// same operation fstatat.
	sysFstatAt = syscall.SYS_NEWFSTATAT
)
