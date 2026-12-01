package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The witness side of the root choice. mountinfo_test.go asks our own code where the
// filesystem root of a path is; the tests here ask something else — coreutils — and
// compare the two. Keeping them in separate files is what holds both inside the NFR-9
// size rule, and it puts the two independent routes to one answer in different places,
// which is the point of having two.

func TestFSRootByDevice(t *testing.T) {
	dir := t.TempDir()
	got, err := fsRootByDevice(dir)
	if err != nil {
		t.Fatalf("fsRootByDevice(%q): %v", dir, err)
	}
	// The whole point of the fallback is the walk up: it has to stop where the device
	// changes, not at the directory it was given. The earlier assertion here accepted
	// the argument back, so a version that never walked up passed (R6-3). The witness is
	// coreutils' own answer to "which mount point is this path under" — df, with stat as
	// a cross-check — which is the method AC-8 prescribes.
	if want := mountPointFromCoreutils(t, dir); got != want {
		t.Errorf("fsRootByDevice(%q) = %q, want %q (what stat -c %%m reports)", dir, got, want)
	}
	// And it must not stop at the argument when the argument is deep inside a mount.
	deep := filepath.Join(dir, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := fsRootMust(t, deep); got == deep {
		t.Errorf("fsRootByDevice(%q) returned the argument itself; the walk up never happened", deep)
	}
	if got, want := fsRootMust(t, deep), mountPointFromCoreutils(t, deep); got != want {
		t.Errorf("fsRootByDevice(%q) = %q, want %q", deep, got, want)
	}
	root, err := fsRootByDevice("/")
	if err != nil {
		t.Fatalf("fsRootByDevice(/): %v", err)
	}
	if root != "/" {
		t.Errorf("fsRootByDevice(/) = %q, want /", root)
	}
	if _, err := fsRootByDevice(dir + "/does-not-exist"); err == nil {
		t.Error("fsRootByDevice accepted a missing directory")
	}
}
