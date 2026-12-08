package main

// Where initResolvePath sends --init (FR-20, FR-57, FR-41). The function answers about a
// path and the filesystem it stands on, so most of it is testable without root: the
// namespace test (initsymlink_test.go) proves which basket gets created, and this one pins
// the path the mount table is then asked about.
//
// Two rules are kept apart on purpose. The directory part is resolved through the kernel, so
// a link in it names the filesystem the object will land on. The last component is not
// resolved, because `--init link` prepares the filesystem a later move of that same operand
// will use, and a move moves the link itself (FR-33).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitResolvePathKeepsTheRulesOfTheMovePath(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		op   string
		want string
		err  string
	}{
		// The directory is resolved: the operand belongs to the filesystem `real` is on.
		{name: "a link in the directory", op: filepath.Join(link, "data"), want: filepath.Join(real, "data")},
		{name: "a link in the directory, missing tail", op: filepath.Join(link, "not-there"),
			want: filepath.Join(real, "not-there")},
		// The last component is not: an operand that is a link is moved as a link.
		{name: "a link as the operand", op: link, want: link},
		{name: "a link as the operand, trailing slash", op: link + "/", want: link},
		{name: "a loop as the operand", op: loop, want: loop},
		// Nothing beyond the root to resolve, and the root itself.
		{name: "a missing path at the top", op: "/initresolvetest-absent", want: "/initresolvetest-absent"},
		{name: "the root", op: "/", want: "/"},
		// A dot component is resolved by the kernel while it can be, and refused where the
		// kernel cannot look past it: text over a missing component would be a guess.
		{name: "a dot in an existing directory", op: filepath.Join(dir, ".", "real"), want: real},
		{name: "a dotdot over an existing directory", op: filepath.Join(real, "..", "real"), want: real},
		// Written by hand: filepath.Join would clean the ".." away before the resolver saw it,
		// and cleaning over a component that does not exist is the very thing being refused.
		{name: "a dotdot past a missing component", op: dir + "/absent/sub/../real",
			err: "cannot be resolved past a component that does not exist"},
		// An empty component is the same directory; keeping it would make a "//" (FR-20).
		{name: "an empty component in a missing tail", op: dir + "/absent//sub/x",
			want: dir + "/absent/sub/x"},
		// EACCES, ELOOP and friends are the kernel's answer about a path that exists, and a
		// textual answer would name a place this path does not reach.
		{name: "a link loop in the directory", op: filepath.Join(loop, "x"), err: "too many links"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := initResolvePath(tc.op)
			if tc.err != "" {
				if err == nil {
					t.Fatalf("initResolvePath(%q) = %q, want the refusal %q", tc.op, got, tc.err)
				}
				if !strings.Contains(err.Error(), tc.err) {
					t.Errorf("error = %v, want it to say %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("initResolvePath(%q) = %v", tc.op, err)
			}
			if got != tc.want {
				t.Errorf("initResolvePath(%q) = %q, want %q", tc.op, got, tc.want)
			}
		})
	}

	// A trailing dot names the directory, and the link is resolved with it: the operand is
	// the directory the link leads to, not the link (the move refuses `link/.` outright).
	if got, err := initResolvePath(link + "/."); err != nil || got != real {
		t.Errorf("initResolvePath(%q) = %q, %v, want %q", link+"/.", got, err, real)
	}

	// Relative operands are made absolute against the working directory, and only then
	// resolved. The directory of this test may itself sit behind a link (TMPDIR), so the
	// expectation is resolved the same way.
	root := canonicalPath(t, dir)
	t.Chdir(dir)
	if err := os.Mkdir(filepath.Join(dir, "reldir"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ op, want string }{
		{op: "reldir", want: filepath.Join(root, "reldir")},
		{op: "./reldir/missing", want: filepath.Join(root, "reldir", "missing")},
		{op: ".", want: root},
	} {
		got, err := initResolvePath(tc.op)
		if err != nil {
			t.Errorf("initResolvePath(%q) = %v", tc.op, err)
			continue
		}
		if got != tc.want {
			t.Errorf("initResolvePath(%q) = %q, want %q", tc.op, got, tc.want)
		}
	}
}
