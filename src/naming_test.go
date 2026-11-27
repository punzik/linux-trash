package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// fixedClock is the timestamp AC-13 talks about: 2026-11-27 09:41:12 UTC.
var fixedClock = time.Date(2026, 11, 27, 9, 41, 12, 0, time.UTC)

func TestTrashNameLayout(t *testing.T) {
	for _, tc := range []struct {
		basename string
		at       time.Time
		want     string
	}{
		{"report.pdf", fixedClock, "261127094112-report.pdf"},
		{"..hidden", fixedClock, "261127094112-..hidden"},
		{"f", fixedClock.In(time.FixedZone("UTC+5", 5*3600)), "261127094112-f"},
		{"f", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), "260102030405-f"},
		// Byte semantics: no UTF-8 normalisation, no case folding.
		{"\xc3\xa9", fixedClock, "261127094112-\xc3\xa9"},
		{"\xff\xfe", fixedClock, "261127094112-\xff\xfe"},
		{"new\nline", fixedClock, "261127094112-new\nline"},
	} {
		got, err := trashName(tc.basename, tc.at, 0)
		if err != nil || got != tc.want {
			t.Errorf("trashName(%q, %s) = %q, want %q", tc.basename, tc.at, got, tc.want)
		}
	}
}

func TestTrashNameIsAlwaysWithinLimit(t *testing.T) {
	// Whatever the input, the result must leave room for the collision suffix.
	names := []string{
		strings.Repeat("a", 254),
		strings.Repeat("a", 255),
		strings.Repeat("a", 300),
		strings.Repeat("\x00\xff", 200),
		strings.Repeat("é", 200), // multi-byte, counted in bytes
	}
	for _, max := range []int{0, 255, 25} {
		for _, n := range names {
			got, err := trashName(n, fixedClock, max)
			if err != nil {
				t.Fatal(err)
			}
			limit := max
			if limit <= 0 {
				limit = defaultNameMax
			}
			if len(got) > limit-nameReserve {
				t.Errorf("trashName(len=%d, max=%d) = %q has %d bytes, want at most %d",
					len(n), max, got, len(got), limit-nameReserve)
			}
			if len(got) == 0 {
				t.Errorf("trashName(len=%d, max=%d) is empty", len(n), max)
			}
		}
	}
}

func TestTrashNameTruncationKeepsHashOfFullName(t *testing.T) {
	// Two names that share a long prefix must not collide once truncated (FR-31).
	long := strings.Repeat("x", 250)
	a, err := trashName(long+"-first", fixedClock, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := trashName(long+"-second", fixedClock, 0)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("truncated names collide: %q", a)
	}
	stamp := fixedClock.UTC().Format(nameTimeLayout) + "-"
	room := defaultNameMax - truncatedMaxSlack - len(stamp) - hashSuffixLen
	if !strings.HasPrefix(a, stamp+long[:room]) {
		t.Errorf("truncated name = %q, want the prefix %q", a, stamp+long[:room])
	}
	// The suffix is "-" plus 8 hex digits (FR-31).
	suffix := strings.TrimPrefix(a, stamp+long[:room])
	if len(suffix) != hashSuffixLen || suffix[0] != '-' {
		t.Errorf("hash suffix = %q, want 8 hex digits after a dash", suffix)
	}
	if _, err := fmt.Sscanf(suffix, "-%08x", new(uint32)); err != nil {
		t.Errorf("hash suffix %q is not 8 hex digits: %v", suffix, err)
	}
	// Same input, same hash: deterministic.
	if again, err := trashName(long+"-first", fixedClock, 0); err != nil || again != a {
		t.Error("truncated name is not deterministic")
	}
}

func TestTrashNameRefusesALimitBelowTheFloor(t *testing.T) {
	// FR-31 bounds the name by the limit it was given. Producing a name longer than
	// that "because the floor is 25" would be a silent over-long name: the only
	// correct answer is an error, and the engine never gets here because
	// nameLimitFrom refuses such a file system first (R4-5).
	long := strings.Repeat("q", 300)
	for _, max := range []int{-1, 1, 6, 10, 20, minNameMax - 1} {
		got, err := trashName(long, fixedClock, max)
		if err == nil {
			t.Errorf("nameMax=%d: got %q, want an error", max, got)
			continue
		}
		if got != "" {
			t.Errorf("nameMax=%d: returned %q next to an error", max, got)
		}
		if !errors.Is(err, errNameLimit) {
			t.Errorf("nameMax=%d: error %v does not wrap errNameLimit", max, err)
		}
	}
	// The floor itself is still accepted, and 0 still means the default.
	if _, err := trashName(long, fixedClock, minNameMax); err != nil {
		t.Errorf("nameMax=%d (the floor) = %v, want it accepted", minNameMax, err)
	}
	if _, err := trashName(long, fixedClock, 0); err != nil {
		t.Errorf("nameMax=0 = %v, want the default limit", err)
	}
}

func TestTrashNameRefusesNamesThatAreNotEntries(t *testing.T) {
	// The engine hands trashName the last component of an operand path. Anything
	// that could not be one entry means the caller is broken, and producing a name
	// for it would move a file to a place the index cannot describe.
	for _, bad := range []string{"", "/", "a/b", ".", ".."} {
		got, err := trashName(bad, fixedClock, 0)
		if err == nil {
			t.Errorf("trashName(%q) = %q, want an error", bad, got)
		}
		if got != "" {
			t.Errorf("trashName(%q) returned %q next to an error, want the empty string", bad, got)
		}
	}
	// Names that only look relative are fine: FR-10 quotes them, they are ordinary
	// bytes inside a directory entry.
	for _, ok := range []string{"-leading-dash", "--", " ", "..", "...", "..x"} {
		if ok == ".." || ok == "." {
			continue
		}
		if _, err := trashName(ok, fixedClock, 0); err != nil {
			t.Errorf("trashName(%q) = %v, want it accepted", ok, err)
		}
	}
}

func TestCollisionNames(t *testing.T) {
	base := "261127094112-f"
	first, ok := collisionName(base, 0, 0)
	if !ok || first != base {
		t.Errorf("collisionName(_, 0) = %q/%v, want the plain name", first, ok)
	}
	for n := 1; n <= 12; n++ {
		got, ok := collisionName(base, n, 0)
		want := fmt.Sprintf("%s-%d", base, n)
		if !ok || got != want {
			t.Errorf("collisionName(_, %d) = %q/%v, want %q", n, got, ok, want)
		}
	}
	if _, ok := collisionName(base, collisionLimit+1, 0); ok {
		t.Error("collisionName accepted a suffix beyond the FR-32 limit")
	}
	if _, ok := collisionName(base, -1, 0); ok {
		t.Error("collisionName accepted a negative suffix")
	}
	// The last allowed suffix still fits into the file name limit.
	long := strings.Repeat("z", defaultNameMax-5)
	if got, ok := collisionName(long, collisionLimit, 0); !ok || len(got) > defaultNameMax {
		t.Errorf("worst-case suffix = %q/%v (len %d)", got, ok, len(got))
	}
	// A base that already fills the limit cannot take a suffix.
	if _, ok := collisionName(strings.Repeat("z", defaultNameMax), 1, 0); ok {
		t.Error("collisionName accepted a suffix that exceeds the limit")
	}
}

func TestNameReserveMatchesWorstSuffix(t *testing.T) {
	// The reserve exists for "-9999"; if the limit of FR-32 ever changes, this
	// test has to be updated together with it.
	if got := len(fmt.Sprintf("-%d", collisionLimit)); got != nameReserve {
		t.Errorf("worst suffix is %d bytes but nameReserve is %d", got, nameReserve)
	}
}

func TestTruncatedNameKeepsTheFR31Reserve(t *testing.T) {
	// FR-31 fixes the reserve for the collision counter: a truncated name stays
	// truncatedMaxSlack bytes under the limit, so "-9999" always still fits.
	long := strings.Repeat("m", 400)
	for _, tc := range []struct{ nameMax, wantMax int }{
		{0, defaultNameMax - truncatedMaxSlack},
		{255, 245},
		{100, 90},
		{minNameMax, minNameMax - truncatedMaxSlack},
	} {
		nameMax := tc.nameMax
		if nameMax == 0 {
			nameMax = defaultNameMax
		}
		got, err := trashName(long, fixedClock, tc.nameMax)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > tc.wantMax {
			t.Errorf("trashName(nameMax=%d) = %d bytes, want at most %d: %q",
				tc.nameMax, len(got), tc.wantMax, got)
		}
		if s, ok := collisionName(got, collisionLimit, nameMax); !ok || len(s) > nameMax {
			t.Errorf("worst-case suffix on nameMax=%d: %q ok=%v, want it within %d bytes", nameMax, s, ok, nameMax)
		}
	}
}

func TestTruncatedNameNeverStartsWithADash(t *testing.T) {
	// A name that starts with "-" is confusing in listings and in scripts; the
	// fallback for very small name limits must not produce one.
	for _, max := range []int{minNameMax, 26, 30, 40, 60} {
		got, err := trashName(strings.Repeat("q", 400), fixedClock, max)
		if err != nil {
			t.Fatal(err)
		}
		if got[0] == '-' {
			t.Errorf("nameMax=%d produced %q, which starts with a dash", max, got)
		}
	}
}

func TestNameLimitFrom(t *testing.T) {
	for _, tc := range []struct {
		nameLen uint64
		want    int
		wantErr bool
	}{
		{0, defaultNameMax, false},    // some filesystems report 0: treat as unknown
		{255, 255, false},             // ext4, tmpfs, zfs, btrfs
		{1530, defaultNameMax, false}, // vfat reports the LFS limit, not the component limit
		{14, 0, true},                 // below the floor: refuse instead of rounding up
		{minNameMax, minNameMax, false},
	} {
		got, err := nameLimitFrom(tc.nameLen)
		if tc.wantErr {
			if err == nil {
				t.Errorf("nameLimitFrom(%d) = %d, want an error", tc.nameLen, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("nameLimitFrom(%d) = %d, %v, want %d", tc.nameLen, got, err, tc.want)
		}
	}
	// f_namelen of the filesystem the tests run on must be usable.
	n, err := statfsNameLen(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nameLimitFrom(n); err != nil {
		t.Errorf("nameLimitFrom(f_namelen=%d of the test filesystem) = %v", n, err)
	}
}

func TestTruncatedNameShapeAtEveryNameLimit(t *testing.T) {
	// FR-31 as revised: the name is shortened to limit − 2*nameReserve, stays free
	// of the "--" an empty basename would produce, always starts with a digit (so
	// it never looks like an option), and still accepts the worst-case FR-32
	// suffix without leaving the limit.
	tm := time.Date(2026, 11, 27, 14, 32, 0, 0, time.UTC)
	for _, max := range []int{25, 26, 27, 30, 31, 32, 33, 35, 40, 60, 100, 255} {
		got, err := trashName(strings.Repeat("q", 400), tm, max)
		if err != nil {
			t.Fatal(err)
		}
		limit := max
		if limit < minNameMax {
			limit = minNameMax
		}
		if strings.Contains(got, "--") {
			t.Errorf("nameMax=%d produced %q with a double dash", max, got)
		}
		if got[0] < '0' || got[0] > '9' {
			t.Errorf("nameMax=%d produced %q, which does not start with a digit", max, got)
		}
		if len(got) > limit-2*nameReserve {
			t.Errorf("nameMax=%d produced %d bytes, want at most %d", max, len(got), limit-2*nameReserve)
		}
		suffixed, ok := collisionName(got, collisionLimit, limit)
		if !ok || len(suffixed) > limit {
			t.Errorf("nameMax=%d: worst suffix %q (ok=%v) does not fit into %d", max, suffixed, ok, limit)
		}
	}
}

func TestTrashNameOfABaseNameStartingWithADash(t *testing.T) {
	// FR-31 fixes the shape as "<timestamp>-<basename>", so a file whose own name
	// begins with "-" produces a name containing "--". That is not the defect R2-9
	// was about (there the double dash came from an *empty* remainder after
	// truncation) and it is not worth an exception in the format: the name is still
	// a single entry, never relative, and never starts with a dash itself. The case
	// is pinned so a later change cannot "fix" it by dropping the timestamp's
	// separator and making the two parts ambiguous.
	got, err := trashName("-x", fixedClock, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := "261127094112--x"; got != want {
		t.Errorf("trashName of a name starting with a dash = %q, want %q", got, want)
	}
	if got[0] == '-' {
		t.Errorf("the name %q starts with a dash", got)
	}
}

// TestNameDigestGoldenValues pins the algorithm FR-31 names. Without fixed values the
// tests only check that the digest is eight hex digits and stable, so replacing
// SHA-256 with anything else — which is exactly the drift rev.9 was written to remove
// — stays green (R6-4). The expected strings are the first four bytes of `sha256sum`.
func TestNameDigestGoldenValues(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"abc", "ba7816bf"},
		{"x", "2d711642"},
		{"", "e3b0c442"},
		{"report.pdf", "6466e450"},
		{"отчёт.txt", "7a1915fe"}, // byte-wise, C-locale semantics (FR-8)
	} {
		if got := nameDigest(tc.in); got != tc.want {
			t.Errorf("nameDigest(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
