package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Filesystem-root discovery (FR-20) and the mounted-subtree check (FR-29), both
// read from /proc/self/mountinfo (mountinfo(5)) without walking any tree.
//
// A mountinfo line is:
//
//	36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
//	|  |  |     |     |    |            |        | |    |
//	id par dev  root  mnt  opts    optional fields  sep fstype source superopts
//
// The optional fields stop at the "-" separator, so the fields after the
// separator are located by finding it rather than by counting. Paths are escaped
// with octal codes for the bytes 0x20, 0x09, 0x0a and 0x5c.

// mountEntry is one mount point of the current mount namespace.
type mountEntry struct {
	// id and parent are the mount IDs; parent is the direct parent in the tree,
	// not the path prefix. They are kept for the diagnostics of --fsck.
	id     int
	parent int
	// dev is the encoded st_dev of the filesystem (major:minor).
	dev uint64
	// root is the subtree of the source that is mounted here; for an ordinary
	// mount it is "/". A non-root value means the mount shows only part of the
	// filesystem, which does not change where its .trash lives.
	root string
	// mountPoint is the decoded absolute path, never with a trailing slash
	// except for the root "/".
	mountPoint string
	// fsType is the filesystem name from the line, e.g. "ext4" or "proc".
	fsType string
	source string
}

// parseMountinfo reads a mountinfo stream. A malformed line is an error out of this
// function; what the caller does with that answer is FR-20's business, and it falls back
// to the device rule rather than refusing — so an unusable table changes the chosen trash
// root to the one the device rule names, in the listing and in a move alike. Since D4-4
// (2026-12-07) that fallback says so: a root selection that lands on the device rule
// because the table was unusable prints one warning line on stderr. The warning is not
// this function's to print — it does not know whether a fallback will follow, and the
// warning belongs to the point where the choice is made — see dev/stage4.md D4-4.
func parseMountinfo(r io.Reader) ([]mountEntry, error) {
	var out []mountEntry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	line := 0
	for sc.Scan() {
		line++
		text := sc.Text()
		if strings.Trim(text, " ") == "" {
			continue
		}
		e, err := parseMountinfoLine(text)
		if err != nil {
			return nil, fmt.Errorf("mountinfo line %d: %w", line, err)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("mountinfo: %w", err)
	}
	return out, nil
}

func parseMountinfoLine(text string) (mountEntry, error) {
	var e mountEntry
	// Fields before the "-" separator, then fstype, source, super options.
	sep := strings.Index(text, " - ")
	if sep < 0 {
		return e, fmt.Errorf("missing separator in %q", text)
	}
	left, err := splitMountinfoFields(text[:sep])
	if err != nil {
		return e, err
	}
	right, err := splitMountinfoFields(text[sep+3:])
	if err != nil {
		return e, err
	}
	if len(left) < 6 {
		return e, fmt.Errorf("too few fields before the separator: %q", text)
	}
	if len(right) < 2 {
		return e, fmt.Errorf("too few fields after the separator: %q", text)
	}

	if e.id, err = strconv.Atoi(left[0]); err != nil {
		return e, fmt.Errorf("mount id: %w", err)
	}
	if e.parent, err = strconv.Atoi(left[1]); err != nil {
		return e, fmt.Errorf("parent id: %w", err)
	}
	if e.dev, err = parseDev(left[2]); err != nil {
		return e, err
	}
	// Everything after the mount options and before the separator is an optional
	// field (mountinfo(5): id parent dev root mount-point options fields...).
	// Checking them is what turns a mount point that was not octal-escaped into an
	// error instead of a silently truncated path (a raw space would otherwise look
	// like one more optional field).
	for _, opt := range left[6:] {
		if !isOptionalField(opt) {
			return e, fmt.Errorf("field %q is neither an optional mount field nor part of an escaped mount point", opt)
		}
	}
	e.root = unescapeMountPath(left[3])
	mountPoint := unescapeMountPath(left[4])
	// The kernel reports canonical mount points. Normalizing here means a table
	// from TRASH_MOUNTINFO cannot smuggle "//" or "." into a path that is later
	// compared component-wise with operands.
	mountPoint, err = normalizeAbsPath(mountPoint)
	if err != nil {
		return e, fmt.Errorf("mount point: %w", err)
	}
	e.mountPoint = mountPoint
	e.fsType = right[0]
	e.source = right[1]
	return e, nil
}

// splitMountinfoFields splits one side of a mountinfo line on the single ASCII space
// that separates its fields. strings.Fields is wrong here: it splits on every Unicode
// space, and the kernel escapes only 0x20, 0x09, 0x0a and 0x5c in a path — so a mount
// point holding U+00A0 or U+0085 would be cut in two, the field count would stop
// matching, and one such line would make the whole table unusable (FR-29 would then be
// skipped for every operand). An empty field is a double space, which is not a format
// mountinfo(5) produces: the line is reported rather than guessed at.
func splitMountinfoFields(s string) ([]string, error) {
	fields := strings.Split(s, " ")
	for _, f := range fields {
		if f == "" {
			return nil, fmt.Errorf("empty field in %q", s)
		}
	}
	return fields, nil
}

// parseDev converts the "major:minor" field into the same value st_dev has, so
// that a mount entry can be compared with a stat result (FR-21).
func parseDev(s string) (uint64, error) {
	maj, min, ok := strings.Cut(s, ":")
	if !ok {
		return 0, fmt.Errorf("bad device %q", s)
	}
	major, err := strconv.ParseUint(maj, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("bad major in %q", s)
	}
	minor, err := strconv.ParseUint(min, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("bad minor in %q", s)
	}
	// new_encode_dev() from the kernel, which is what stat() reports in st_dev:
	// (minor & 0xff) | (major << 8) | ((minor & ~0xff) << 12).
	return (minor & 0xff) | (major << 8) | ((minor &^ 0xff) << 12), nil
}

// unescapeMountPath decodes the octal escapes mountinfo uses for the bytes that
// would break a space-separated format.
func unescapeMountPath(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			v := uint8(s[i+1]-'0')*64 + uint8(s[i+2]-'0')*8 + uint8(s[i+3]-'0')
			b.WriteByte(v)
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// isOptionalField reports whether a field is one of the optional fields
// mountinfo(5) defines between the mount options and the "-" separator.
func isOptionalField(f string) bool {
	switch {
	case f == "unbindable":
		return true
	case strings.HasPrefix(f, "shared:"), strings.HasPrefix(f, "master:"),
		strings.HasPrefix(f, "propagate_from:"):
		return true
	}
	return false
}

// normalizeAbsPath collapses duplicate slashes, "." components and a trailing
// slash. It refuses ".." on purpose: only the kernel can resolve it correctly,
// because a ".." below a symbolic link is not the parent the text suggests. The
// engine resolves ".." with openat/readlink before calling fsRootFor (FR-20).
func normalizeAbsPath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("path %q is not absolute", p)
	}
	var kept []string
	for _, c := range strings.Split(p[1:], "/") {
		switch c {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf("path %q still contains \"..\"; resolve it with openat/readlink first", p)
		}
		kept = append(kept, c)
	}
	return "/" + strings.Join(kept, "/"), nil
}

// checkCanonicalPath enforces the input contract of fsRootFor and mountedInside:
// an absolute path with no ".", ".." or empty components. Symlink resolution
// belongs to the caller (FR-20 resolves the directory part), and a path that
// still contains ".." would silently select the wrong filesystem, which is how
// trash entries end up on another partition.
func checkCanonicalPath(path string) error {
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("path %q is not absolute", path)
	}
	if path == "/" {
		return nil
	}
	for _, c := range strings.Split(path[1:], "/") {
		if c == "" || c == "." || c == ".." {
			return fmt.Errorf("path %q is not canonical (component %q); resolve it first", path, c)
		}
	}
	return nil
}

// cleanMountPath collapses the trailing slash so path comparison is purely
// textual. Normalizing a mount point happens while parsing (see parseMountinfoLine);
// this is for paths built while walking a table.
func cleanMountPath(p string) string {
	if p == "/" {
		return "/"
	}
	for len(p) > 1 && strings.HasSuffix(p, "/") {
		p = p[:len(p)-1]
	}
	return p
}

// isPathPrefix reports whether dir is dir itself or an ancestor of path,
// comparing whole path components only: /tmpfoo is not inside /tmp.
func isPathPrefix(dir, path string) bool {
	if dir == "/" {
		return true
	}
	if !strings.HasPrefix(path, dir) {
		return false
	}
	return len(path) == len(dir) || path[len(dir)] == '/'
}

// fsRootFor returns the entry whose mount point is the longest prefix of path
// (FR-20). path must be absolute with its directory part already resolved.
func fsRootFor(path string, entries []mountEntry) (mountEntry, error) {
	if err := checkCanonicalPath(path); err != nil {
		return mountEntry{}, err
	}
	best := mountEntry{}
	found := false
	for _, e := range entries {
		if !isPathPrefix(e.mountPoint, path) {
			continue
		}
		// ">=" on purpose: mountinfo lists overlays after the mounts they hide, so
		// for two entries with the same mount point the last one is the visible
		// filesystem. Taking the first would classify a covered ext4 as itself.
		if !found || len(e.mountPoint) >= len(best.mountPoint) {
			best, found = e, true
		}
	}
	if !found {
		return mountEntry{}, fmt.Errorf("no mount point covers %q", path)
	}
	return best, nil
}

// mountedInside returns the mount points that lie strictly inside path, sorted
// by path (FR-29). The operand itself is not reported: being a mount point is
// the separate "filesystem root" case of FR-23.
func mountedInside(path string, entries []mountEntry) ([]mountEntry, error) {
	// Same rule as fsRootFor: a path that still contains "." or ".." cannot be
	// compared with mount points textually. This returns an error rather than an
	// empty list: the caller is the FR-29 check, and "no mounts inside" must never
	// be the answer produced by an input the check could not read.
	if err := checkCanonicalPath(path); err != nil {
		return nil, err
	}
	// One entry per mount point. mountinfo can list the same path twice when an
	// overlay or a bind mount hides another filesystem there, and the second listing
	// is the visible one (the rule fsRootFor applies at line "last one is the visible
	// filesystem"). Reporting both would print the FR-29 message twice for one
	// subtree and would leave stage 1c to rediscover the same rule (R6-7).
	at := map[string]int{}
	var out []mountEntry
	for _, e := range entries {
		if e.mountPoint == path {
			continue
		}
		if !isPathPrefix(path, e.mountPoint) {
			continue
		}
		if i, seen := at[e.mountPoint]; seen {
			out[i] = e // later listing wins: it is the one that is visible
			continue
		}
		at[e.mountPoint] = len(out)
		out = append(out, e)
	}
	sortMountEntries(out)
	return out, nil
}

func sortMountEntries(entries []mountEntry) {
	// Insertion sort on a small slice: mountinfo has tens of entries, and this
	// keeps the order of equal paths stable without pulling in sort.
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j].mountPoint < entries[j-1].mountPoint; j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
}

// fsRootByDevice is the FR-20 fallback for when mountinfo is unreadable: walk up
// from dir until st_dev changes, and return the last directory on the same
// device. dir itself must exist.
func fsRootByDevice(dir string) (string, error) {
	// Same contract as fsRootFor: this returns a path the caller will build a trash
	// directory under, and a "." or ".." left in it would put the basket somewhere
	// else than the file system the operand is on (FR-20, R4-6).
	if err := checkCanonicalPath(dir); err != nil {
		return "", err
	}
	st, err := lstatPath(dir)
	if err != nil {
		return "", err
	}
	dev := st.Dev
	current := cleanMountPath(dir)
	for {
		parent := cleanMountPath(dirUp(current))
		if parent == current {
			return current, nil
		}
		pst, err := lstatPath(parent)
		if err != nil {
			return "", err
		}
		if pst.Dev != dev {
			return current, nil
		}
		current = parent
	}
}

// dirUp drops the last component of an absolute path.
func dirUp(path string) string {
	if path == "/" {
		return "/"
	}
	i := strings.LastIndexByte(path, '/')
	if i <= 0 {
		return "/"
	}
	return path[:i]
}

// readMountTable reads a mountinfo table. The path is a parameter so that a test
// can feed a synthetic table; otherwise FR-20 and FR-29 are pure logic.
func readMountTable(path string) ([]mountEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseMountinfo(f)
}

// The FR-20 root lookup, as the engine calls it. Until substage 1b the chain
// mountinfoPath → readMountTable → fsRootFor → fsRootByDevice existed only inside
// tests, which meant the fallback FR-20 promises was unreachable in the binary
// (R7-2/R8-6). This is the one place that decides the order, so the decision is
// written down here:
//
//   1. the path must be canonical — refused before anything is read;
//   2. the mount table from mountinfoPath() decides, longest mount point wins;
//   3. the table is *unusable* (unreadable, unparsable, or covering nothing for
//      this path) → the st_dev walk. An empty table counts as unusable: it parses,
//      and answering "no mount point covers /x" for a path that is obviously under
//      "/" would be a bug, not an FR-20 fallback.
//
// The source of the answer is part of the result because FR-21 (cross-device) and
// FR-22 (pseudo-filesystem) have different evidence in the two modes: only the
// mount table names the filesystem, and statfs f_type is the fallback there too.

// rootSource tells how a root was found, which is what FR-22 reads to decide
// whether it has the evidence it needs.
type rootSource int

const (
	rootFromMountinfo rootSource = iota
	rootFromDevice
)

func (s rootSource) String() string {
	if s == rootFromDevice {
		return "st_dev"
	}
	return "mountinfo"
}

// fsRootSelection is the answer of the FR-20 lookup for one operand.
type fsRootSelection struct {
	// root is the filesystem root path: canonical, no trailing slash but "/".
	root string
	// dev is st_dev of that filesystem, which is what FR-21 compares with the
	// st_dev of the operand.
	dev uint64
	// source records which of the two FR-20 modes produced the answer.
	source rootSource
	// entry is the covering mount entry; zero in the st_dev mode, where there is
	// no filesystem name to report (FR-22 then falls back to statfs f_type).
	entry mountEntry
}

// fsRootOf selects the filesystem root of path, whose directory part must already
// be resolved (FR-20). path may be a file: the st_dev walk only needs it to exist.
// The optional stderr is where the D4-4 fallback warning goes (see fsView.rootOf);
// a call without it stays silent.
func fsRootOf(path string, stderr ...io.Writer) (fsRootSelection, error) {
	if err := checkCanonicalPath(path); err != nil {
		return fsRootSelection{}, err
	}
	entries, tableErr := readMountTable(mountinfoPath())
	// D4-4's warning condition: the table could not be used at all. Named apart from
	// FR-20's "unusable", which also covers a readable table that does not cover the
	// path — that case stays silent here.
	tableBroken := tableErr != nil || len(entries) == 0
	if tableErr == nil && len(entries) > 0 {
		e, err := fsRootFor(path, entries)
		if err == nil {
			return fsRootSelection{root: e.mountPoint, dev: e.dev, source: rootFromMountinfo, entry: e}, nil
		}
		tableErr = err
	}
	// The fallback of FR-20: walk up until st_dev changes. It answers the same
	// question with less evidence, so the reason the table was unusable is kept in
	// the error only when this fails too — otherwise the caller would have nothing
	// to report about a root chosen without the mount table.
	//
	// D4-4: the unusable-table fallback warns here, once per call. A table that was
	// read but does not cover the path is not this case — see fsView.rootOf.
	if tableBroken && len(stderr) > 0 && stderr[0] != nil {
		diagf(stderr[0], "warning: mount table unreadable, falling back to device rules")
	}
	root, dev, devErr := fsRootByDeviceWithDev(path)
	if devErr != nil {
		return fsRootSelection{}, fmt.Errorf(
			"cannot find the filesystem root of %s: mount table %q is unusable (%v), and the "+
				"st_dev fallback failed too: %w", quoteName(path), mountinfoPath(), tableErr, devErr)
	}
	return fsRootSelection{root: root, dev: dev, source: rootFromDevice}, nil
}

// fsRootByDeviceWithDev is fsRootByDevice plus the st_dev of the root it picked,
// which FR-21 needs and the caller would otherwise have to lstat again.
func fsRootByDeviceWithDev(path string) (string, uint64, error) {
	root, err := fsRootByDevice(path)
	if err != nil {
		return "", 0, err
	}
	st, err := lstatPath(root)
	if err != nil {
		return "", 0, err
	}
	return root, st.Dev, nil
}
