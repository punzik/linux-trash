package main

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// A synthetic table that covers the parsing details of mountinfo(5): optional
// fields, escaped paths, nested mounts, bind mounts with a non-root source
// subtree, and the device encoding used by stat.

const syntheticMountinfo = `1 0 8:1 / / rw,relatime - ext4 /dev/sda1 rw
14 1 0:3 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw
15 1 0:4 / /sys rw,nosuid,nodev,noexec,relatime - sysfs sysfs rw
23 1 0:12 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw
31 1 8:1 /home/user /home/user rw,relatime - ext4 /dev/sda1 rw
36 1 8:1 /srv/data /mnt/link-to-np rw,relatime master:2 - ext4 /dev/sda1 rw
41 1 0:20 / /tmp/space\040name rw,relatime - tmpfs tmpfs rw
44 1 0:22 /inner /mnt/inner-sub rw,relatime - zfs tank/ds rw
47 1 8:2 / /boot rw,relatime - vfat /dev/sda2 rw,fmask=0022
51 1 0:31 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw
`

func mustTable(t *testing.T) []mountEntry {
	t.Helper()
	entries, err := parseMountinfo(strings.NewReader(syntheticMountinfo))
	if err != nil {
		t.Fatalf("parseMountinfo: %v", err)
	}
	if len(entries) != 10 {
		t.Fatalf("parsed %d entries, want 10: %+v", len(entries), entries)
	}
	return entries
}

func TestParseMountinfoFields(t *testing.T) {
	entries := mustTable(t)

	root := entries[0]
	if root.mountPoint != "/" || root.fsType != "ext4" || root.source != "/dev/sda1" {
		t.Errorf("root entry = %+v", root)
	}
	if root.dev != 8<<8|1 {
		t.Errorf("root dev = %#x, want %#x (8:1 in st_dev encoding)", root.dev, 8<<8|1)
	}

	// Optional fields (master:2) must not shift the fields after the separator.
	master := entries[5]
	if master.fsType != "ext4" || master.source != "/dev/sda1" {
		t.Errorf("entry with an optional field = %+v", master)
	}
	if master.id != 36 || master.parent != 1 {
		t.Errorf("ids = %d/%d, want 36/1", master.id, master.parent)
	}

	// \040 is a space.
	spaced := entries[6]
	if spaced.mountPoint != "/tmp/space name" {
		t.Errorf("escaped mount point = %q", spaced.mountPoint)
	}

	// A bind mount whose source subtree is not "/" still owns its mount point.
	sub := entries[7]
	if sub.root != "/inner" || sub.mountPoint != "/mnt/inner-sub" || sub.fsType != "zfs" {
		t.Errorf("subtree mount = %+v", sub)
	}
}

func TestParseMountinfoMalformed(t *testing.T) {
	for _, tc := range []struct{ name, line string }{
		{"no separator", "1 0 8:1 / / rw,relatime ext4 /dev/sda1 rw"},
		{"too few fields", "1 0 8:1 / - ext4 /dev/sda1 rw"},
		{"too few tail fields", "1 0 8:1 / / rw - ext4"},
		{"non numeric id", "x 0 8:1 / / rw - ext4 /dev/sda1 rw"},
		{"bad device", "1 0 8x1 / / rw - ext4 /dev/sda1 rw"},
		{"relative mount point", "1 0 8:1 / tmp rw - ext4 /dev/sda1 rw"},
	} {
		if _, err := parseMountinfo(strings.NewReader(tc.line + "\n")); err == nil {
			t.Errorf("%s: parseMountinfo accepted %q", tc.name, tc.line)
		}
	}
}

func TestParseMountinfoSkipsBlankLines(t *testing.T) {
	entries, err := parseMountinfo(strings.NewReader("\n  \n1 0 8:1 / / rw - ext4 /dev/sda1 rw\n\n"))
	if err != nil {
		t.Fatalf("parseMountinfo: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
}

func TestFSRootForLongestPrefix(t *testing.T) {
	entries := mustTable(t)

	for _, tc := range []struct {
		path, want string
	}{
		{"/", "/"},
		{"/home/user/report.pdf", "/home/user"},
		{"/home/user/projects/linux-trash/src/main.go", "/home/user"},
		{"/tmp/x", "/tmp"},
		{"/tmp/space name/f", "/tmp/space name"},
		{"/tmp/space names/f", "/tmp"}, // not a component match
		{"/proc/self/mem", "/proc"},
		{"/mnt/link-to-np/x", "/mnt/link-to-np"},
		{"/mnt/other/x", "/"},
		{"/srv/data/x", "/"}, // the bind mount is at /mnt/link-to-np, not here
		{"/boot/efi/file", "/boot"},
		{"/sys/fs/cgroup/foo", "/sys/fs/cgroup"},
	} {
		got, err := fsRootFor(tc.path, entries)
		if err != nil {
			t.Errorf("fsRootFor(%q): %v", tc.path, err)
			continue
		}
		if got.mountPoint != tc.want {
			t.Errorf("fsRootFor(%q) = %q, want %q", tc.path, got.mountPoint, tc.want)
		}
	}
}

func TestFSRootForRelativePathIsNotSilentlyWrong(t *testing.T) {
	entries := mustTable(t)
	// A relative operand must never be matched against mount points by text:
	// the caller resolves it first. Only absolute paths are accepted.
	if _, err := fsRootFor("tmp/x", entries); err == nil {
		t.Error("fsRootFor accepted a relative path")
	}
}

func TestMountedInside(t *testing.T) {
	entries := mustTable(t)

	inside, err := mountedInside("/tmp", entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(inside) != 1 || inside[0].mountPoint != "/tmp/space name" {
		t.Errorf("mountedInside(/tmp) = %+v, want only /tmp/space name", inside)
	}

	// The operand itself is the filesystem-root case, not a nested mount.
	if got, err := mountedInside("/tmp/space name", entries); err != nil || len(got) != 0 {
		t.Errorf("mountedInside of a mount point = %+v, want none", got)
	}

	// A sibling whose name merely starts with the same bytes is not inside.
	if got, err := mountedInside("/tmp/space", entries); err != nil || len(got) != 0 {
		t.Errorf("mountedInside(/tmp/space) = %+v, want none", got)
	}

	// / is the whole namespace: everything else is inside it.
	if got, err := mountedInside("/", entries); err != nil || len(got) != 9 {
		t.Errorf("mountedInside(/) = %d entries, want 9 (every mount but / itself)", len(got))
	}
	// Order is by path, so the diagnostic is deterministic.
	inner, err := mountedInside("/", entries)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(inner); i++ {
		if inner[i-1].mountPoint >= inner[i].mountPoint {
			t.Fatalf("mountedInside(/) is not sorted: %q then %q",
				inner[i-1].mountPoint, inner[i].mountPoint)
		}
	}
}

func TestIsPathPrefix(t *testing.T) {
	for _, tc := range []struct {
		dir, path string
		want      bool
	}{
		{"/", "/anything", true},
		{"/tmp", "/tmp", true},
		{"/tmp", "/tmp/x", true},
		{"/tmp", "/tmpfoo", false},
		{"/tmp/x", "/tmp", false},
		{"/tmp/", "/tmp/x", true}, // trailing slash is normalised away
	} {
		if got := isPathPrefix(cleanMountPath(tc.dir), tc.path); got != tc.want {
			t.Errorf("isPathPrefix(%q, %q) = %v, want %v", tc.dir, tc.path, got, tc.want)
		}
	}
}

func TestUnescapeMountPath(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain", "plain"},
		{`space\040name`, "space name"},
		{`tab\011x`, "tab\tx"},
		{`nl\012x`, "nl\nx"},
		{`slash\134x`, `slash\x`},
		{`trailing\`, `trailing\`}, // not a valid escape, kept as-is
		{`\40`, `\40`},             // only three octal digits are an escape
		{"\xc3\xa9utf8", "\xc3\xa9utf8"},
	} {
		if got := unescapeMountPath(tc.in); got != tc.want {
			t.Errorf("unescapeMountPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReadMountTableReal(t *testing.T) {
	// The parser must handle the real table of this machine, including any
	// optional field the kernel emits that the synthetic table does not have.
	entries, err := readMountTable("/proc/self/mountinfo")
	if err != nil {
		t.Fatalf("readMountTable(/proc/self/mountinfo): %v", err)
	}
	if len(entries) < 5 {
		t.Fatalf("only %d entries parsed from the real mountinfo", len(entries))
	}
	root, err := fsRootFor(t.TempDir()+"/file", entries)
	if err != nil {
		t.Fatalf("fsRootFor: %v", err)
	}
	if root.mountPoint != "/" {
		t.Logf("note: the test scratch directory is on %q (%s)", root.mountPoint, root.fsType)
	}
	// Every parsed mount point must exist: a parsing bug would show up as a path
	// that cannot be statted.
	//
	// "Cannot be statted" is read narrowly here. A path the parser invented is ENOENT
	// and that is the bug this loop looks for. EACCES is not: on a host running
	// containers, /proc/self/mountinfo lists other users' mounts — an overlay
	// `/var/lib/docker/overlay2/<id>/merged` or an `/run/docker/netns/<id>` is a real
	// mount point that an unprivileged user cannot stat. Failing on that is a false
	// failure of the parser, and it is what a developer on such a host sees, so the
	// case is reported and skipped rather than counted. Inside the container gate the
	// table holds only this container's mounts and the branch never fires.
	for _, e := range entries {
		if _, err := lstatPath(e.mountPoint); err != nil {
			if errnoOf(err) == syscall.EACCES {
				t.Logf("note: mount point %q from %s belongs to someone else (EACCES); existence not checkable",
					e.mountPoint, e.fsType)
				continue
			}
			t.Errorf("mount point %q from %s cannot be statted: %v", e.mountPoint, e.fsType, err)
		}
	}
}

// fsRootMust calls fsRootByDevice and fails the test on an error.
func fsRootMust(t *testing.T, path string) string {
	t.Helper()
	root, err := fsRootByDevice(path)
	if err != nil {
		t.Fatalf("fsRootByDevice(%q): %v", path, err)
	}
	return root
}

// one and passing.
// mountPointFromCoreutils asks an external program which mount point a path is under.
// It is deliberately an external program: the guard against a fallback that stops too
// early has to come from something other than our own reading of the same system.
//
// AC-8 names `df --output=target`, and that is the witness it answers to. `stat -c %m`
// is asked as well and the two have to agree: they reach the answer by different routes
// (df through the mount table, stat through the path), so a machine where they disagree
// is a machine this test cannot trust either way, and saying so is better than picking
// one and passing.
func mountPointFromCoreutils(t *testing.T, path string) string {
	t.Helper()
	haveDf := exec.Command("df", "--version").Run() == nil
	_, statErr := exec.LookPath("stat")
	haveStat := statErr == nil
	if !haveDf && !haveStat {
		t.Skip("neither df nor stat is available: AC-8 has no external witness here")
	}

	var fromDf, fromStat string
	if haveDf {
		out, err := exec.Command("df", "--output=target", path).Output()
		if err != nil {
			t.Fatalf("df --output=target %q: %v", path, err)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		fromDf = strings.TrimSpace(lines[len(lines)-1])
		if fromDf == "" || !strings.HasPrefix(fromDf, "/") {
			t.Fatalf("df --output=target %q answered %q, want a path", path, string(out))
		}
	}
	if haveStat {
		out, err := exec.Command("stat", "-c", "%m", path).Output()
		if err != nil {
			t.Fatalf("stat -c %%m %q: %v", path, err)
		}
		fromStat = strings.TrimSpace(string(out))
	}
	if haveDf && haveStat && fromDf != fromStat {
		t.Fatalf("the two witnesses disagree about %q: df says %q, stat says %q", path, fromDf, fromStat)
	}
	if fromDf != "" {
		return fromDf
	}
	t.Logf("df is not available; %q is witnessed by stat alone", path)
	return fromStat
}

func TestPathsMustBeCanonical(t *testing.T) {
	// A path that still contains "." or ".." cannot be compared with mount points
	// textually: it would select a filesystem the operand is not on, which is how
	// trash entries end up on the wrong partition (FR-20, FR-21).
	entries := mustTable(t)
	for _, bad := range []string{"", "tmp/x", "/tmp/../etc/passwd", "/tmp/./x", "/tmp//x", "/tmp/x/", "/./x", "/..", "/../"} {
		if _, err := fsRootFor(bad, entries); err == nil {
			t.Errorf("fsRootFor(%q) accepted a non-canonical path", bad)
		}
		if got, err := mountedInside(bad, entries); err == nil || got != nil {
			t.Errorf("mountedInside(%q) = %+v, %v; want an error and no entries", bad, got, err)
		}
	}
	for _, good := range []string{"/", "/tmp", "/tmp/x", "/tmp/space name/f", "/sys/fs/cgroup"} {
		if _, err := fsRootFor(good, entries); err != nil {
			t.Errorf("fsRootFor(%q) = %v, want it accepted", good, err)
		}
	}
}

func TestNormalizeAbsPath(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"/", "/"},
		{"/tmp", "/tmp"},
		{"/tmp/", "/tmp"},
		{"/tmp//x", "/tmp/x"},
		{"/tmp/./x", "/tmp/x"},
		{"/./tmp/x", "/tmp/x"},
	} {
		got, err := normalizeAbsPath(tc.in)
		if err != nil {
			t.Errorf("normalizeAbsPath(%q) = %v, want %q", tc.in, err, tc.want)
			continue
		}
		if got != tc.want {
			t.Errorf("normalizeAbsPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// ".." is refused, never resolved by text: under a symlink it is not the
	// directory the text suggests.
	for _, in := range []string{"/tmp/../etc", "/..", "/a/b/..", "../a"} {
		if got, err := normalizeAbsPath(in); err == nil {
			t.Errorf("normalizeAbsPath(%q) = %q, want an error", in, got)
		}
	}
}

func TestFSRootForOverlappingMountsPicksTheVisibleOne(t *testing.T) {
	// mountinfo lists a stack in mount order, so the last entry for a path is the
	// filesystem that is actually visible. Taking the first would classify the
	// covered filesystem instead (FR-20, FR-22).
	entries, err := parseMountinfo(strings.NewReader(
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw\n" +
			"9 1 8:1 /data /data rw - ext4 /dev/sda1 rw\n" +
			"12 1 0:33 / /data rw,nosuid - tmpfs tmpfs rw\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := fsRootFor("/data/f", entries)
	if err != nil {
		t.Fatal(err)
	}
	if got.fsType != "tmpfs" || got.dev != 0<<8|33 {
		t.Errorf("fsRootFor(/data/f) = %s dev %#x, want the visible tmpfs", got.fsType, got.dev)
	}

	// The same rule decides the FR-22 verdict: a proc mount covering a real
	// filesystem must be reported as pseudo, not as the filesystem underneath.
	entries, err = parseMountinfo(strings.NewReader(
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw\n" +
			"14 1 0:3 / /mnt rw - ext4 /dev/sda1 rw\n" +
			"21 1 0:40 / /mnt rw - proc proc rw\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err = fsRootFor("/mnt/file", entries)
	if err != nil {
		t.Fatal(err)
	}
	if pseudoFSByName(got.fsType) != "proc" {
		t.Errorf("root of /mnt/file is %s, want proc (mounted over ext4)", got.fsType)
	}
}

func TestParseMountinfoRejectsUnescapedMountPoint(t *testing.T) {
	// The kernel escapes spaces, tabs and newlines in mount points. A table that
	// does not (a hand-made TRASH_MOUNTINFO fixture, a truncated read) must fail
	// instead of silently losing the tail of the path.
	if _, err := parseMountinfo(strings.NewReader(
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:3 / /deep set rw - ext4 d1 rw\n")); err == nil {
		t.Error("a mount point with a raw space was accepted")
	}
	// The same path, correctly escaped, parses as one mount point.
	entries, err := parseMountinfo(strings.NewReader(
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:3 / /deep\\040set rw - ext4 d1 rw\n"))
	if err != nil {
		t.Fatal(err)
	}
	if entries[1].mountPoint != "/deep set" {
		t.Errorf("mount point = %q, want /deep set", entries[1].mountPoint)
	}
}

func TestParseMountinfoAcceptsAllOptionalFields(t *testing.T) {
	entries, err := parseMountinfo(strings.NewReader(
		"1 0 8:1 / / rw shared:2 master:3 propagate_from:4 unbindable - ext4 /dev/sda1 rw\n"))
	if err != nil {
		t.Fatalf("all documented optional fields must parse: %v", err)
	}
	if entries[0].mountPoint != "/" {
		t.Errorf("mount point = %q", entries[0].mountPoint)
	}
}

func TestMountPointsAreNormalizedWhileParsing(t *testing.T) {
	// The kernel always reports a canonical mount point, but a table supplied
	// through TRASH_MOUNTINFO is operator input. Comparing a mount point
	// component-wise against an operand only works if both sides are normalized, so
	// parsing normalizes and refuses anything that would change meaning.
	table := "14 0 0:44 / //tmp//x rw - ext4 /dev/sda1 rw\n" +
		"15 0 0:45 / /mnt/./y rw - ext4 /dev/sda2 rw\n"
	entries, err := parseMountinfo(strings.NewReader(table))
	if err != nil {
		t.Fatalf("parseMountinfo() = %v, want the table accepted", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if got := entries[0].mountPoint; got != "/tmp/x" {
		t.Errorf("mount point = %q, want the normalized %q", got, "/tmp/x")
	}
	if got := entries[1].mountPoint; got != "/mnt/y" {
		t.Errorf("mount point = %q, want the normalized %q", got, "/mnt/y")
	}
	// A ".." mount point would make the textual comparison against an operand
	// meaningless, so the line is refused instead of being resolved by guesswork.
	if _, err := parseMountinfo(strings.NewReader("16 0 0:46 / /mnt/../z rw - ext4 /dev/sda3 rw\n")); err == nil {
		t.Error("a mount point with \"..\" was accepted, want a parse error")
	}
	if _, err := mountedInside("/tmp/x", entries); err != nil {
		t.Errorf("mountedInside(\"/tmp/x\") = %v, want no error for a canonical path", err)
	}
}

func TestFsRootByDeviceRefusesNonCanonicalPaths(t *testing.T) {
	// The fallback walk-up builds a path out of its input, so the same input
	// contract as fsRootFor applies: what comes back must be a path the caller can
	// concatenate with ".trash" and still mean the operand's own file system.
	dir := t.TempDir()
	for _, bad := range []string{dir + "/.", dir + "/./x", dir + "/..", dir + "/../x", dir + "/", "rel/x", "x//y"} {
		root, err := fsRootByDevice(bad)
		if err == nil {
			t.Errorf("fsRootByDevice(%q) = %q, want an error for a non-canonical path", bad, root)
		}
	}
	// A canonical path still works.
	root, err := fsRootByDevice(dir)
	if err != nil {
		t.Fatalf("fsRootByDevice(%q) = %v, want a root", dir, err)
	}
	if root != dir && !strings.HasPrefix(dir, root) {
		t.Errorf("fsRootByDevice(%q) = %q, want it to be the directory or an ancestor", dir, root)
	}
}

func TestMountedInsideReportsEachPathOnce(t *testing.T) {
	// An overlay on top of a bind mount of the same directory: mountinfo lists both,
	// the later one is what a process sees. FR-29 has to say "this subtree is a
	// different filesystem" once, naming the filesystem that is actually visible,
	// and stage 1c must not have to deduplicate the list itself (R6-7).
	entries := mustTable(t)
	overlaid := append([]mountEntry{}, entries...)
	overlaid = append(overlaid,
		mountEntry{mountPoint: "/a/b", fsType: "ext4", source: "/dev/sda2", id: 70},
		mountEntry{mountPoint: "/a/b", fsType: "overlay", source: "overlay", id: 71},
		mountEntry{mountPoint: "/a/c", fsType: "tmpfs", source: "tmpfs", id: 72},
	)
	got, err := mountedInside("/a", overlaid)
	if err != nil {
		t.Fatalf("mountedInside: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("mountedInside(/a) = %d entries (%v), want 2: one per mount point", len(got), got)
	}
	if got[0].mountPoint != "/a/b" || got[1].mountPoint != "/a/c" {
		t.Errorf("mountedInside(/a) = %v, want /a/b then /a/c", got)
	}
	if got[0].fsType != "overlay" {
		t.Errorf("mount point /a/b reported as %q, want the visible filesystem (overlay, listed last)",
			got[0].fsType)
	}
}
