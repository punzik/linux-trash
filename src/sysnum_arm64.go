//go:build linux && arm64

package main

import "syscall"

// Syscall numbers the syscall package does not export, for linux/arm64. See the
// note in sysnum_amd64.go about 0 and about wrong-but-valid numbers.
const (
	// sysRenameat2 is renameat2 in the asm-generic table, right after renameat.
	sysRenameat2 = 276
	// sysFstatAt is SYS_fstatat: arm64 has the asm-generic name, not the amd64
	// newfstatat.
	sysFstatAt = syscall.SYS_FSTATAT
)
