package main

import (
	"strings"
	"testing"
)

// The format rule of mountinfo(5) that the parser must not lose: fields are separated
// by single ASCII spaces, and the kernel escapes only space, tab, newline and backslash
// in a path, so any other whitespace inside a mount point is a path byte.
//
// U+00A0 in a mount point is not an escape. Splitting the line on Unicode whitespace
// would cut the path in two, reject the line, and in doing so make the whole table
// unusable.
func TestParseMountinfoKeepsNonASCIIWhitespaceInAPath(t *testing.T) {
	body := "1 0 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n" +
		"2 1 8:2 / /srv/nb\u00a0dir rw,relatime - xfs /dev/sdb1 rw\n"
	entries, err := parseMountinfo(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parseMountinfo: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if want := "/srv/nb\u00a0dir"; entries[1].mountPoint != want || entries[1].fsType != "xfs" || entries[1].source != "/dev/sdb1" {
		t.Errorf("entry = %+v, want mount point %q", entries[1], want)
	}
	inside, err := mountedInside("/srv", entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(inside) != 1 || inside[0].mountPoint != "/srv/nb\u00a0dir" {
		t.Errorf("mountedInside(/srv) = %+v, want the non-ASCII mount", inside)
	}
}

// The other half of the same rule: a line is never guessed at. A line that is only
// non-ASCII whitespace is not a blank line (a blank line is ASCII spaces, which the
// reader skips), and a doubled separator is not a field — both are reported, because a
// table that cannot be read must not look like one that says "nothing is mounted".
func TestParseMountinfoRejectsDamagedSpacing(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"non-ASCII whitespace only", "\u00a0\u00a0\n"},
		{"doubled separator", "1  0 8:1 / / rw - ext4 /dev/sda1 rw\n"},
		{"trailing space", "1 0 8:1 / / rw - ext4 /dev/sda1 rw \n"},
	} {
		if entries, err := parseMountinfo(strings.NewReader(tc.body)); err == nil {
			t.Errorf("%s: parseMountinfo accepted %q as %+v", tc.name, tc.body, entries)
		}
	}
}
