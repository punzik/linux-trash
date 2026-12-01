package main

import "strings"

// GNU shell-escape quoting of file names (FR-10), as produced by
// coreutils quotearg()/quoteaf() under the C locale. The exact byte-level
// behaviour is pinned by the recorded corpus in testdata/rm-baseline
// (TestQuoteNameMatchesRmCorpus), generated from rm 9.11 with LC_ALL=C.
//
// Rules, in the order they are applied:
//
//  1. A name made only of printable bytes (0x20..0x7e) is quoted in one piece:
//     in double quotes when it contains a single quote and nothing that would
//     need escaping inside double quotes (see doubleQuoteSafe), otherwise in
//     single quotes with every internal ' replaced by '\''. A backslash needs
//     no escape inside single quotes and is emitted as is.
//  2. A name containing a non-printable byte (including every byte >= 0x80,
//     which the C locale treats as non-printable) is rendered by the
//     close/reopen state machine in quoteEscaped: one single-quoted segment,
//     closed around each $'...' run (short escapes \a \b \f \n \r \t \v, \\ for
//     a backslash, \NNN octal otherwise), with a literal ' written as \'
//     outside the quotes.
//  3. Consequently a name whose first byte is not a plain printable character
//     starts with an empty segment: "\n" renders as ''$'\n', not $'\n'.
//
// Deviation from rm (X-9): rm honours LC_CTYPE, so under a UTF-8 locale it
// prints non-ASCII bytes literally. trash always uses the C-locale (byte)
// form, which keeps the output stable across locales (NFR-8).

const (
	printMin = 0x20
	printMax = 0x7e
)

// shortEscapes maps a byte to its $'...' shorthand, as used by GNU quotearg.
var shortEscapes = map[byte]string{
	'\a': `\a`,
	'\b': `\b`,
	'\f': `\f`,
	'\n': `\n`,
	'\r': `\r`,
	'\t': `\t`,
	'\v': `\v`,
}

func isPrintable(b byte) bool { return b >= printMin && b <= printMax }

// doubleQuoteSafe reports whether every byte may appear inside the double
// quoted form. The set is exactly the one for which rm 9.11 keeps that form:
// alphanumerics plus space and ' %'+,-.:@]_ . Any other printable byte -
// the shell specials ! " # $ & ( ) * ; < = > ? [ \ ^ ` { | ~ - makes rm fall
// back to single quotes with the embedded quote escaped outside them.
//
// Two bytes are positional: '#' and '~' are tolerated at the very start of the
// name ('#'b renders as "#'b") but forbid the form anywhere else
// ('a#'b renders as single-quoted). Derived from a brute-force probe of
// rm 9.11 and pinned by the q-form-XX and q-form-XX-first corpus cases.
func doubleQuoteSafe(name string) bool {
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case strings.IndexByte(" %'+,-.:@]_", c) >= 0:
		case c == '#' || c == '~':
			// Allowed only as the first byte, exactly like rm.
			if i > 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// quoteName returns the name as it must appear in human diagnostics. The empty
// name renders as an empty single-quoted segment, which is what rm prints for a
// name that cannot be created anyway.
func quoteName(name string) string {
	if !needsEscaping(name) {
		if strings.ContainsRune(name, '\'') && doubleQuoteSafe(name) {
			return `"` + name + `"`
		}
		return quotePrintable(name)
	}
	return quoteEscaped(name)
}

// quoteEscaped renders a name that contains at least one non-printable byte.
//
// rm does not split such a name into independent quoted runs; it keeps one
// single-quoted segment open and closes/reopens it around every $'...' run:
//
//   - the segment is opened before the first byte, so a name starting with a
//     non-printable byte renders as ”$'\N' and one starting with a quote as
//     ”\”'...;
//   - a literal ' cannot live inside single quotes, so rm closes the segment,
//     writes \' outside it and immediately reopens it: "\001'b" renders as
//     ”$'\001'\”b';
//   - the segment is closed before a $'...' run and at the end if still open.
//
// Every one of those transitions is pinned by a case in the corpus (q-esc-*,
// q-lead-quote-ctrl, q-only-newline, ...), which came from a brute-force probe
// of rm 9.11 over the alphabet {a, ', ", \, \001}.
func quoteEscaped(name string) string {
	var b strings.Builder
	inQuotes := true
	b.WriteByte('\'')

	for i := 0; i < len(name); {
		switch c := name[i]; {
		case isPrintable(c) && c != '\'':
			j := i
			for j < len(name) && isPrintable(name[j]) && name[j] != '\'' {
				j++
			}
			if !inQuotes {
				b.WriteByte('\'')
				inQuotes = true
			}
			b.WriteString(name[i:j])
			i = j

		case c == '\'':
			if inQuotes {
				b.WriteByte('\'')
			}
			b.WriteString(`\'`)
			b.WriteByte('\'')
			inQuotes = true
			i++

		default:
			j := i
			for j < len(name) && !isPrintable(name[j]) {
				j++
			}
			if inQuotes {
				b.WriteByte('\'')
				inQuotes = false
			}
			b.WriteString("$'" + escapeSegment(name[i:j]) + "'")
			i = j
		}
	}

	if inQuotes {
		b.WriteByte('\'')
	}
	return b.String()
}

// quotePrintable renders a printable run inside single quotes.
func quotePrintable(run string) string {
	return "'" + strings.ReplaceAll(run, "'", `'\''`) + "'"
}

// needsEscaping reports whether the name contains a byte that cannot appear
// inside a plain single-quoted segment.
func needsEscaping(name string) bool {
	for i := 0; i < len(name); i++ {
		if !isPrintable(name[i]) {
			return true
		}
	}
	return false
}

// escapeSegment renders a run of non-printable bytes inside $'...'.
func escapeSegment(run string) string {
	var b strings.Builder
	for i := 0; i < len(run); i++ {
		c := run[i]
		switch {
		case c == '\\':
			b.WriteString(`\\`)
		default:
			if s, ok := shortEscapes[c]; ok {
				b.WriteString(s)
				continue
			}
			writeOctal(&b, c)
		}
	}
	return b.String()
}

// writeOctal appends the three-digit octal escape of c (\NNN). Byte values are
// 0..255, so exactly three octal digits always fit.
func writeOctal(b *strings.Builder, c byte) {
	const digits = "01234567"
	b.WriteByte('\\')
	b.WriteByte(digits[(c>>6)&7])
	b.WriteByte(digits[(c>>3)&7])
	b.WriteByte(digits[c&7])
}

// quoteShellCommand renders a name so that it can be pasted into a shell command,
// the style GNU coreutils calls "shell" (sh-quote.c: shell_quote_alloc) and uses
// where it prints a command rather than a file name — one of those places is the
// leading-hyphen hint of FR-7, `Try 'rm ./-foo' to remove the file '-foo'.`
//
// It is not quoteName. That one is the "shell-always-already-quoted" style
// (quotearg), which every diagnostic in this program uses and which puts every
// name in quotes; the command style leaves a name alone when the shell would
// accept it unchanged, so the suggestion reads as `./-foo` and not `'./-foo'`.
//
// The rules, measured against rm 9.11 (a per-byte probe over `-a<char>b`, plus
// `-d/f` for the separator that cannot appear inside a file name):
//
//  1. an empty name renders as ”;
//  2. a name whose every byte is alphanumeric or one of "#%+,-./:@]{}~" needs no
//     quoting and is returned as it stands. That set is not the one behind
//     quoteName's diagnostics: `=` is quoted here, and `{ } ] # ~` are not;
//  3. a name containing a single quote and nothing outside the set that
//     doubleQuoteSafe describes is wrapped in double quotes — the same predicate
//     quoteName uses for its double-quoted form;
//  4. anything else goes into single quotes, with every internal ' written as
//     '\”.
//
// Two differences from rm remain, and both are recorded as X-22 in §11: a name
// with non-printable bytes is kept as it is here while rm rewrites it with
// $'...', and rule 3 does not always pick the form rm picks (a name mixing '
// with a `=`). Neither changes *what the suggestion
// names* — and that is the property that matters, held in place by
// TestLeadingHyphenHintSuggestionNamesTheFile over names built from control
// bytes and shell specials.
func quoteShellCommand(name string) string {
	if name == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case strings.IndexByte("#%+,-./:@]{}~", c) >= 0:
		default:
			safe = false
		}
	}
	if safe {
		return name
	}
	// The double-quoted form is available exactly where quoteName would also
	// pick it — the same predicate, measured the same way. Which is the
	// convenient result: one rule for "can this name live inside double quotes",
	// not two that can drift apart.
	if strings.ContainsRune(name, '\'') && doubleQuoteSafe(name) {
		return `"` + name + `"`
	}
	var b strings.Builder
	b.WriteByte('\'')
	for i := 0; i < len(name); i++ {
		if name[i] == '\'' {
			b.WriteString(`'\''`)
			continue
		}
		b.WriteByte(name[i])
	}
	b.WriteByte('\'')
	return b.String()
}
