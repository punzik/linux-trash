package main

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

// errBadBaseName marks a name that cannot be an entry inside the trash directory.
var errBadBaseName = errors.New("invalid file name")

// errNameLimit marks a file system whose file-name limit cannot be used: 0 means
// the value is unusable, and a limit below minNameMax means the FR-31 scheme does
// not fit. Refusing is safer than guessing a limit the file system may not honour.
var errNameLimit = errors.New("unsupported file-name limit")

// Trash naming (FR-31).
//
// A trash name is the UTC timestamp "YYMMDDHHMMSS-", the original file name, and,
// for names that had to be shortened, 8 hex digits identifying the original name.
// Name resolution inside a user's directory is done by namingCandidate, which
// appends "-1", "-2" and so on when the preferred name is taken.
const (
	// nameTimeLayout is the FR-31 timestamp prefix; 64-bit years are impossible in
	// this layout by construction, so no separate year check is needed.
	nameTimeLayout = "060102150405"
	// nameReserve is the room kept for the "-N" collision counter that
	// namingCandidate may add and still stay within the file-name limit.
	nameReserve = 5
	// defaultNameMax is the usual EXT4/XFS/Btrfs limit for one path component.
	defaultNameMax = 255
	// minNameMax is the smallest file-name limit this scheme is designed for. The
	// preferred name is "15-byte timestamp + original name", so below this value
	// the timestamp alone would not fit. Real Linux filesystems report 255, and
	// 255 is the only value the engine expects to see; the arithmetic below is
	// correct for any limit of minNameMax or larger so that a hypothetical
	// filesystem with a smaller f_namelen cannot produce an over-long name.
	minNameMax = 25
	// truncatedMaxSlack is FR-31's reserve: a truncated name stays 10 bytes under
	// the limit, which leaves room for the collision counter as well.
	truncatedMaxSlack = 2 * nameReserve
	// collisionLimit is the FR-32 limit: after this many "-N" suffixes the engine
	// reports the name as unresolvable instead of searching further.
	collisionLimit = 9999
	// hashSuffixLen is the length of the "-%08x" digest trashName appends.
	hashSuffixLen = 9
)

// collisionName returns the name for the n-th collision candidate of base, and
// reports false when n is beyond the FR-32 limit or the suffix would not fit into
// nameMax. n == 0 is the preferred name itself, so the caller can use one
// function for the whole search.
func collisionName(base string, n, nameMax int) (string, bool) {
	if n < 0 || n > collisionLimit {
		return "", false
	}
	name := base
	if n > 0 {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	if nameMax <= 0 {
		nameMax = defaultNameMax
	}
	if len(name) > nameMax {
		return "", false
	}
	return name, true
}

// trashName returns the preferred trash name for basename at the given instant and
// file-name limit (FR-31). It refuses a name that could not be a single directory
// entry: the caller passes the last component of an operand path, so a separator
// or a relative component reaching this function means the engine is broken.
func trashName(basename string, t time.Time, nameMax int) (string, error) {
	if basename == "" || strings.ContainsRune(basename, '/') || basename == "." || basename == ".." {
		return "", fmt.Errorf("%w: %q cannot be a name inside the trash directory",
			errBadBaseName, basename)
	}
	if nameMax == 0 {
		// Callers that do not know the file system limit pass 0.
		nameMax = defaultNameMax
	}
	if nameMax < minNameMax {
		// Refused rather than rounded up: FR-31 states the bound as a function of the
		// limit that was passed, and a name of 25 bytes next to a limit of 10 would be
		// a name the caller asked us not to produce. A real file system with such an
		// f_namelen is already refused by nameLimitFrom, so reaching this branch means
		// the caller did not consult the file system.
		return "", fmt.Errorf("%w: the name limit %d is below the %d bytes this scheme needs",
			errNameLimit, nameMax, minNameMax)
	}
	stamp := t.UTC().Format(nameTimeLayout) + "-"
	name := stamp + basename
	truncatedMax := nameMax - truncatedMaxSlack
	if len(name) <= truncatedMax {
		return name, nil
	}
	// Keep the timestamp, keep a prefix of the basename, and identify the full name
	// with 8 hex digits of the digest of the whole original name (FR-31). Truncation
	// therefore cannot merge two names that merely share a prefix, and the full name
	// stays recoverable from the index (NFR-2).
	//
	// SHA-256 truncated to the first 4 bytes is what FR-31 asks for. A collision is
	// not a safety problem here: the digest only shortens a display name, the index
	// keeps the full source path, and a name already in the basket is never
	// overwritten, only suffixed (FR-30, FR-32).
	hash := "-" + nameDigest(basename)
	// room is the space left for the basename itself. Zero is allowed: a name of
	// just the timestamp and the digest is still within the limit.
	if room := truncatedMax - len(stamp) - len(hash); room >= 0 {
		if len(basename) > room {
			basename = basename[:room]
		}
		if basename == "" {
			// Nothing of the original name fits. The timestamp's own separator is
			// dropped so the digest supplies the only dash in the name.
			return strings.TrimSuffix(stamp, "-") + hash, nil
		}
		return stamp + basename + hash, nil
	}
	// The limit is so small that the timestamp and the digest alone do not fit.
	// Keep the beginning of the timestamp instead of the basename: the name then
	// still starts with digits, never with the "-" the digest would put first, and
	// the kept part is shorter than the timestamp so it cannot end in its "-" and
	// produce a name with "--". Such a limit does not occur on Linux filesystems;
	// nameLimitFrom rejects it if it ever does.
	keep := truncatedMax - len(hash)
	if keep < 1 {
		keep = 1
	}
	return stamp[:min(keep, len(stamp)-1)] + hash, nil
}

// nameLimitFrom turns the f_namelen reported by statfs into the limit the name
// scheme uses, or an error when no usable limit can be derived. It is separate
// from nameLimitForDirectory so the arithmetic can be exercised without a real
// filesystem: a device whose f_namelen is smaller than the scheme needs is a
// configuration the engine must refuse instead of guessing.
func nameLimitFrom(fNameLen uint64) (int, error) {
	if fNameLen == 0 {
		// A few filesystems report 0, which means "unknown" rather than "no names".
		// 255 is the limit every mainstream Linux filesystem honours, and if the
		// destination turns out to be stricter, rename fails with ENAMETOOLONG and
		// nothing is lost.
		return defaultNameMax, nil
	}
	if fNameLen > defaultNameMax {
		return defaultNameMax, nil
	}
	if fNameLen < minNameMax {
		return 0, fmt.Errorf("%w: the filesystem allows %d-byte names, this program needs at least %d",
			errNameLimit, fNameLen, minNameMax)
	}
	return int(fNameLen), nil
}

// nameDigest is the 8-hex-digit digest FR-31 appends to a truncated name: the first
// four bytes of SHA-256 over the original name, lower case. Truncation is deliberate
// (the name has to stay inside the file-system limit) and is safe for the reason given
// at the call site: nothing here is trusted to be unique because of this value.
func nameDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%08x", binary.BigEndian.Uint32(sum[:4]))
}
