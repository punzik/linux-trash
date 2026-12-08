package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// The two journal fields that carry a name — `id` and `src` — as byte strings (NFR-8,
// FR-41). A file name is not text: it may hold any byte but 0x00 and 0x2F, and encoding/json
// would replace every byte it cannot decode while writing. The codec lives beside the
// journal rather than inside it because it is the one part a reviewer has to read twice:
// it defines what the journal means by a name, and what counts as damage in one.

// byteString is a journal string that survives a round trip with *arbitrary* bytes.
//
// File names are byte strings (NFR-8), and a name from a latin-1 machine is not
// valid UTF-8. encoding/json turns every byte it cannot decode into U+FFFD *while
// writing*: the journal would silently record "caf\ufffd.txt" for a file named
// caf\xe9.txt, and --restore could never rebuild either the name or the source path.
// So the two fields that carry names are written through this type, which escapes
// every byte >= 0x80 as \u00XX. The line stays valid JSON (FR-40) and decodes back
// byte for byte, with one convention stated here because it is the whole point:
// inside this journal an escape in U+0080..U+00FF means one byte, not a code point.
// A file written by some other program in real UTF-8 therefore reads differently —
// this journal is written by this program, and the reader that matters is the one
// after a crash, where guessing wrong loses a file.
type byteString string

// MarshalJSON writes the value as a JSON string with every non-ASCII byte escaped.
func (b byteString) MarshalJSON() ([]byte, error) {
	out := make([]byte, 0, len(b)+8)
	out = append(out, '"')
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == '"':
			out = append(out, '\\', '"')
		case c == '\\':
			out = append(out, '\\', '\\')
		case c == '\n':
			out = append(out, '\\', 'n')
		case c == '\r':
			out = append(out, '\\', 'r')
		case c == '\t':
			out = append(out, '\\', 't')
		case c < 0x20:
			out = append(out, fmt.Sprintf("\\u%04x", c)...)
		case c < 0x80:
			out = append(out, c)
		default:
			// One byte, not one code point: this is the convention above.
			out = append(out, fmt.Sprintf("\\u%04x", c)...)
		}
	}
	return append(out, '"'), nil
}

// UnmarshalJSON reads back what MarshalJSON wrote: the standard decoder turns
// \u00XX into a code point, and every code point below U+0100 is put back into the
// single byte it came from.
//
// Damage is reported rather than papered over. encoding/json replaces every byte it
// cannot decode with U+FFFD, so a name whose bytes no longer form UTF-8 would arrive
// as a plausible name nobody wrote: the object it describes would be looked up under
// an id that does not exist and reported missing, and --fsck would call the journal
// clean. The writer escapes everything above ASCII, so the bytes on the line are
// either ASCII or damage, and a U+FFFD cannot come from this writer either (a lone
// surrogate escape decodes to exactly that). An error here makes the line malformed,
// which is what FR-44 asks of a reader: one message, one record lost, the rest of the
// journal still read.
func (b *byteString) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	// One check covers both shapes of damage, because the decoder maps both to the same
	// rune: an undecodable byte and a lone surrogate each become U+FFFD. This writer
	// emits U+FFFD itself for nothing — every byte above ASCII is written as \u00XX —
	// so a replacement character here is always the decoder's, never a name.
	if strings.ContainsRune(s, utf8.RuneError) {
		return errJournalStringDamage
	}
	*b = byteString(bytesFromCodePoints(s))
	return nil
}

// errJournalStringDamage is a journal string that cannot name anything: it is reported
// as the malformed line it is, not converted into a name the file never held.
var errJournalStringDamage = errors.New("journal string is not valid UTF-8")

// bytesFromCodePoints maps each rune in U+0080..U+00FF to one byte and leaves
// everything else as the UTF-8 bytes the decoder produced.
func bytesFromCodePoints(s string) string {
	if isASCII(s) {
		return s
	}
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r >= 0x80 && r <= 0xff {
			out = append(out, byte(r))
			continue
		}
		enc := utf8.AppendRune(make([]byte, 0, 4), r)
		out = append(out, enc...)
	}
	return string(out)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
