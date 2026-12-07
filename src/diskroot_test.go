package main

// Roots for the acceptance criteria that need a real filesystem rather than a directory
// under TMPDIR: AC-8's basket at the root of the operand's filesystem, AC-10's root
// operand, and the collision and crash windows of AC-18/AC-14, whose width is the
// journal's fsync. None of these names a path of one machine. The gate names its
// disk-backed volume through TRASH_TEST_DISK_ROOT; everywhere else the usual roots are
// probed, and each candidate that is skipped is logged, because a silently skipped root
// is a hole in a gate.

import (
	"os"
	"path/filepath"
	"syscall"
)

const diskRootEnv = "TRASH_TEST_DISK_ROOT"

// diskRootCandidates returns the roots to try, in order: the one the caller named, then
// the platform's temporary directories and the shared tmpfs. Duplicates are dropped so
// that TMPDIR=/tmp does not probe the same filesystem twice.
func diskRootCandidates() []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = filepath.Clean(p)
		if p == "" || p == "." || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if p := os.Getenv(diskRootEnv); p != "" {
		add(p)
	}
	add(os.TempDir())
	add("/tmp")
	add("/var/tmp")
	add("/dev/shm")
	return out
}

// statDev returns the device of path, following symlinks: a candidate reached through one
// must be judged by the filesystem it lands on, not by the directory holding the link.
func statDev(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil
}
