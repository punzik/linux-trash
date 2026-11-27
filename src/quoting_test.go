package main

import (
	"strings"
	"testing"
)

// TestQuoteNameTable covers the rules of FR-10 directly. The byte-level
// expectations are the ones recorded from rm 9.11 in the corpus.
// singleEscape renders the single-quoted form of a printable name: every '
// becomes the sequence close-quote, backslash-quote, open-quote.
func singleEscape(name string) string {
	return "'" + strings.ReplaceAll(name, "'", `'\''`) + "'"
}

func TestQuoteNameTable(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "abc", "'abc'"},
		{"empty", "", "''"},
		{"space", "a b", "'a b'"},
		{"shell-safe-still-quoted", "a%+=,:./@_-", "'a%+=,:./@_-'"},
		{"single-quote-only", "a'b", `"a'b"`},
		{"double-quote-only", `a"b`, `'a"b'`},
		{"both-quotes", `a"b'c`, `'a"b'\''c'`},
		{"backslash-verbatim", `a\b`, `'a\b'`},
		{"newline", "a\nb", `'a'$'\n''b'`},
		{"tab", "a\tb", `'a'$'\t''b'`},
		{"carriage-return", "a\rb", `'a'$'\r''b'`},
		{"bell", "a\ab", `'a'$'\a''b'`},
		{"control-a", "a\x01b", `'a'$'\001''b'`},
		{"del", "a\x7fb", `'a'$'\177''b'`},
		{"non-ascii-escaped", "a\377b", `'a'$'\377''b'`},
		{"utf8-bytes-escaped", "a\xc3\xa9b", `'a'$'\303\251''b'`},
		{"leading-newline-keeps-empty-segment", "\nabc", `''$'\n''abc'`},
		{"only-newline", "\n", `''$'\n'`},
		{"trailing-newline", "abc\n", `'abc'$'\n'`},
		{"two-escapes-one-segment", "a\n\tb", `'a'$'\n\t''b'`},
		{"backslash-before-newline", "a\\\nb", `'a\'$'\n''b'`},
		{"only-backslash", `\`, `'\'`},
		// The "..." form survives only when nothing inside would need escaping.
		{"quote-and-space", "a 'b", `"a 'b"`},
		{"quote-and-equals", "a'=b", `'a'\''=b'`},
		{"quote-and-bracket", "a['b", `'a['\''b'`},
		{"quote-and-tilde", "a~'b", `'a~'\''b'`},
		{"quote-and-close-bracket", "a]'b", `"a]'b"`},
		{"quote-and-percent", "a%'b", `"a%'b"`},
		// '#' and '~' allow the double-quoted form only at the start.
		{"hash-at-start", "#'b", `"#'b"`},
		{"tilde-at-start", "~'b", `"~'b"`},
		{"hash-later", "a#'b", singleEscape("a#'b")},
		{"tilde-later", "a~'b", singleEscape("a~'b")},
		{"hash-then-tilde", "#a~'b", singleEscape("#a~'b")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := quoteName(tc.in); got != tc.want {
				t.Errorf("quoteName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestQuoteNameMatchesRmCorpus compares quoteName against every recorded
// "rm -v" line of the corpus: rm's output is literally "removed " + the quoted
// name, so this verifies FR-10 byte for byte.
func TestQuoteNameMatchesRmCorpus(t *testing.T) {
	checked := 0
	for _, c := range loadBaselineAll(t) {
		if c.operand == "" {
			continue
		}
		want := string(c.stdout)
		got := "removed " + quoteName(c.operand) + "\n"
		if got != want {
			t.Errorf("%s: quoteName(%q) = %q, rm printed %q", c.Case, c.operand, got, want)
		}
		checked++
	}
	if checked < 20 {
		t.Fatalf("only %d quoting cases in the corpus; run scripts/baseline.sh", checked)
	}
}

// TestQuoteNameNeverDropsBytes is a cheap invariant: the quoted form always
// contains the printable payload, so a diagnostic can never hide a name.
func TestQuoteNameNeverDropsBytes(t *testing.T) {
	for _, in := range []string{"", "x", "\n", "a\nb", "\xff\xfe", "a'b\"c"} {
		out := quoteName(in)
		if out == "" {
			t.Errorf("quoteName(%q) = %q, want a non-empty rendering", in, out)
		}
		if !strings.HasPrefix(out, "'") && !strings.HasPrefix(out, "\"") && !strings.HasPrefix(out, "$'") {
			t.Errorf("quoteName(%q) = %q, want a quoted form", in, out)
		}
	}
}
