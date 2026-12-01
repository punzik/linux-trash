package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The scanner in unlinkguard_test.go matches destructive calls in text with whitespace
// ignored, so a call split over two lines is still a call. That rule is the whole value of
// the guard (NFR-4): a hit that slips past it is a hole, and a hole in a guard is invisible
// from the outside.
//
// Checking the rule by keeping a second copy of the matcher stopped working: the copy walked
// the source from every offset, which is quadratic once comments are blanked into runs of
// spaces, and on the current sources it does not finish. So the oracle here takes the other
// road through the file — `go/scanner` produces the tokens, comments are not tokens at all,
// and the sequence of bytes that can carry a call is what is left after whitespace is
// dropped. Two independent routes to the same question, both linear, which is a stronger
// check than comparing one implementation with a copy of itself: the token route also
// verifies the comment blanking, because a comment that survived into the code would show up
// as a difference between the two strings.

// compactViaTokens returns the file with comments and whitespace removed, the way the token
// stream sees it, and the offset in src of every byte of it.
func compactViaTokens(t *testing.T, src string) (string, []int) {
	t.Helper()
	fset := token.NewFileSet()
	file := fset.AddFile("oracle", fset.Base(), len(src))
	// Positions in a FileSet are 1-based inside the file and fset.Base() moves on as files
	// are added, so the arithmetic is the file's own: file.Offset is what maps a position
	// back to an index into src.
	var s scanner.Scanner
	// No scanner.ScanComments: a comment is not a token, which is exactly the property the
	// live scanner tries to reproduce by blanking comment bytes with spaces.
	s.Init(file, []byte(src), nil, 0)

	var text []byte
	var offsets []int
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		// A semicolon the scanner invented at the end of a line is not in the file: it
		// comes back with the newline as its literal, and keeping it would add bytes the
		// program does not contain. A semicolon that is written out has no literal and is
		// kept.
		if tok == token.SEMICOLON && lit == "\n" {
			continue
		}
		// For IDENT, INT, STRING and friends the literal is the third return value; every
		// other token prints as its own spelling.
		word := lit
		if word == "" {
			word = tok.String()
		}
		base := file.Offset(pos)
		// Bytes, not runes: the comparison is against the file's bytes, and a Cyrillic
		// letter inside a string literal must keep its two bytes.
		//
		// Whitespace is dropped inside literals too. The guard matches with whitespace
		// ignored everywhere, including inside a string, so the oracle that answers "where
		// could a pattern occur" has to ignore it in the same places — otherwise the two
		// views of the file differ by every space in every string literal.
		for i := 0; i < len(word); i++ {
			c := word[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				continue
			}
			text = append(text, c)
			offsets = append(offsets, base+i)
		}
	}
	return string(text), offsets
}

// compactViaBlanking returns the same view built the way the live scanner builds it:
// comments blanked with spaces by the parser, then whitespace dropped.
func compactViaBlanking(t *testing.T, src string) (string, []int) {
	t.Helper()
	code := []byte(src)
	f, err := parser.ParseFile(token.NewFileSet(), "oracle", src, parser.ParseComments)
	if err != nil {
		// The live rule for a file that does not parse: match it as-is, so a parse failure
		// can only ever add hits. The oracle keeps the same rule.
		t.Logf("the file does not parse, both routes match it as-is")
	} else {
		for _, c := range f.Comments {
			for _, ln := range c.List {
				start := fset2offset(src, ln.Pos())
				end := fset2offset(src, ln.End())
				if start < 0 || end > len(code) || start >= end {
					continue
				}
				for i := start; i < end; i++ {
					if code[i] != '\n' {
						code[i] = ' '
					}
				}
			}
		}
	}
	var text []byte
	var offsets []int
	for i := 0; i < len(code); i++ {
		c := code[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		text = append(text, c)
		offsets = append(offsets, i)
	}
	return string(text), offsets
}

// oracleSpans finds, for every pattern, the source ranges where it occurs in the token view.
// Overlapping occurrences are all kept: the question asked of the live scanner is whether
// each of them is covered by one of its hits, and an occurrence inside a hit is covered.
func oracleSpans(text string, offsets []int) map[string][][2]int {
	out := map[string][][2]int{}
	for _, pat := range deletionPatterns {
		needle := strings.ReplaceAll(pat, " ", "")
		if needle == "" {
			continue
		}
		for at := 0; ; {
			k := strings.Index(text[at:], needle)
			if k < 0 {
				break
			}
			j := at + k
			out[pat] = append(out[pat], [2]int{offsets[j], offsets[j+len(needle)-1] + 1})
			at = j + 1 // overlapping occurrences count too: each must be covered
		}
	}
	return out
}

func TestMatchCoversEveryOccurrenceInTheTokenView(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked, occurrences := 0, 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		raw, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)

		tokens, tokenOffsets := compactViaTokens(t, src)
		blanks, blankOffsets := compactViaBlanking(t, src)
		if tokens != blanks || !slices.Equal(tokenOffsets, blankOffsets) {
			// Either a comment leaked into the code the guard reads, or one of the two
			// routes lost bytes. Both mean the guard is reading something other than the
			// program.
			t.Errorf("%s: the token view and the blanked-comment view disagree (%d bytes / "+
				"%d bytes, offsets equal: %v), so at least one of them is not the code",
				e.Name(), len(tokens), len(blanks), slices.Equal(tokenOffsets, blankOffsets))
			continue
		}

		hits := matchDeletionPatterns(src)
		// One reported hit stands for a whole cluster of overlapping ones: "os.Remove" and
		// "RemoveAll" over the same bytes of os.RemoveAll are one call, and the guard
		// deliberately reports the wider one once (R7-1). So the question is not whether
		// this pattern had its own hit, but whether this occurrence is accounted for at
		// all — whether it starts inside something the scanner reported. An occurrence that
		// starts where nothing was reported is a hole.
		covered := func(span [2]int) bool {
			for _, h := range hits {
				if h.start <= span[0] && span[0] < h.end {
					return true
				}
			}
			return false
		}
		for pat, spans := range oracleSpans(tokens, blankOffsets) {
			for _, span := range spans {
				occurrences++
				if !covered(span) {
					line := 1 + strings.Count(src[:span[0]], "\n")
					t.Errorf("%s:%d: the token view holds %q at %d..%d and the scanner found no "+
						"hit over it: a destructive call is invisible to the guard",
						e.Name(), line, pat, span[0], span[1])
				}
			}
		}
		checked++
	}
	if checked < 10 {
		t.Fatalf("only %d files checked: the test is not looking at the program", checked)
	}
	if occurrences < 50 {
		t.Fatalf("the oracle only found %d occurrences across %d files: it is not seeing the code",
			occurrences, checked)
	}
	t.Logf("%d occurrences in %d files, every one of them covered by a hit", occurrences, checked)
}

// TestMatchFindsEveryPatternInEveryLayout writes each pattern out in the shapes a bypass
// would use, and demands a hit in all of them. A pattern that only matches when written
// plainly is not a guard: the split and the comment run are how an innocent-looking edit
// moves a call away from a textual check.
func TestMatchFindsEveryPatternInEveryLayout(t *testing.T) {
	// The call is placed after a long comment because the comment is what a naive matcher
	// drowns in: the blanked run is longer than the pattern, and a matcher that stops
	// looking inside it misses the call that follows.
	longComment := "// " + strings.Repeat("x", 200) + "\n// " + strings.Repeat("y", 200) + "\n"

	for _, pat := range deletionPatterns {
		call := strings.ReplaceAll(pat, " ", "")
		if !strings.Contains(call, "(") && !strings.Contains(call, ".") {
			// A bare constant (SYS_UNLINK, O_TRUNC) is not a call and has no call
			// layout to write; those are covered by TestDeletionPatternsCoverDestructiveCalls
			// and TestDestructiveNameListMatchesTheTextualPatterns, which go red when a
			// constant is dropped from the list. What this test covers is the *call*
			// shapes, where the whitespace rule is what an bypass would lean on.
		}
		// The call as it would be written: the patterns that already end with the
		// parenthesis need only the argument, the rest need the whole call.
		args := call + "(\"x\")"
		if strings.HasSuffix(call, "(") {
			args = call + "\"x\")"
		}
		layouts := []struct {
			name string
			body string
		}{
			{"plain", "\t" + args + "\n"},
			{"split after the dot", "\tos.\n\t\t" + strings.TrimPrefix(args, "os.") + "\n"},
			{"split inside the name", "\t" + args[:3] + "\n\t\t" + args[3:] + "\n"},
			{"tabs inside", "\t" + strings.Replace(args, ".", ".\t\t", 1) + "\n"},
			{"after a long comment", "\t" + args + "\n"},
		}
		for _, l := range layouts {
			if l.name == "split after the dot" && !strings.HasPrefix(call, "os.") {
				continue
			}
			src := "package main\n\n" + longComment + "func f() {\n" + l.body + "}\n"
			hits := matchDeletionPatterns(src)
			found := false
			for _, h := range hits {
				if h.sample == pat {
					found = true
					if h.line != 6 {
						t.Errorf("%s in layout %q: reported on line %d, want 6 (text %q)",
							pat, l.name, h.line, h.text)
					}
				}
			}
			if !found {
				t.Errorf("pattern %q is invisible in layout %q:\n%s", pat, l.name, src)
			}
		}
	}
}

// TestMatchSeesCallsTheParserSees is the same question asked from the third side: the parser
// knows which expressions are calls, so every call whose name a pattern names must be hit.
// This is what catches a guard that only matches the spelling it was written for.
func TestMatchSeesCallsTheParserSees(t *testing.T) {
	src := `package main

import "os"
import "syscall"

func a() { os.Remove("x") }
func b() { os.RemoveAll("x") }
func c() { syscall.Unlink("x") }
func d() { syscall.Unlinkat(0, "x", 0) }
func e() { os.Rename("a", "b") }
func g() { os.Create("x") }
func h() { os.WriteFile("x", nil, 0) }
func i() { f.Truncate(0) }
func j() { syscall.Ftruncate(3, 0) }
func k() { syscall.Rmdir("x") }
func l() {
	os.
		Remove("split")
}
func m() { // two on one line
	syscall.Unlink("one"); syscall.Renameat(0, "a", 0, "b")
}
`
	calls := callNames(src)
	if len(calls) < 12 {
		t.Fatalf("the parser found %d calls, the fixture has at least 12: %+v", len(calls), calls)
	}
	hits := matchDeletionPatterns(src)
	for _, c := range calls {
		if !patternNamesCall(c.name) {
			continue // not something the guard claims to catch
		}
		covered := false
		for _, h := range hits {
			if c.overlaps(h) {
				covered = true
				break
			}
		}
		if !covered {
			t.Errorf("the parser sees the call %s at %d..%d (line %d), the scanner has no hit over it",
				c.name, c.start, c.end, 1+strings.Count(src[:c.start], "\n"))
		}
	}
}

type parsedCall = calleeRange

// callNames returns the calls of the file with the textual name as it is written, and the
// offset of the callee: the same bytes the guard matches, reached through the parser.
// calleeRange is the span of the callee expression itself: "f.Truncate" in
// f.Truncate(0), "syscall.Ftruncate" in syscall.Ftruncate(3, 0).
type calleeRange struct {
	name       string
	start, end int
}

func (c calleeRange) overlaps(h deletionMatch) bool {
	return h.start < c.end && c.start < h.end
}

func callNames(src string) []parsedCall {
	f, err := parser.ParseFile(token.NewFileSet(), "calls.go", src, 0)
	if err != nil {
		return nil
	}
	var out []parsedCall
	base := int(f.Pos()) - 1
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var buf strings.Builder
		if err := renderCallee(&buf, call.Fun); err != nil {
			return true
		}
		out = append(out, calleeRange{name: buf.String(),
			start: int(call.Fun.Pos()) - base, end: int(call.Fun.End()) - base})
		return true
	})
	sort.Slice(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out
}

func renderCallee(buf *strings.Builder, e ast.Expr) error {
	switch x := e.(type) {
	case *ast.Ident:
		buf.WriteString(x.Name)
	case *ast.SelectorExpr:
		if err := renderCallee(buf, x.X); err != nil {
			return err
		}
		buf.WriteString(".")
		buf.WriteString(x.Sel.Name)
	case *ast.CallExpr:
		// A call of a call: the inner one is visited on its own.
		buf.WriteString("(")
		if err := renderCallee(buf, x.Fun); err != nil {
			return err
		}
		buf.WriteString(")")
	case *ast.FuncType:
		buf.WriteString("func()")
	default:
		return errUnsupportedCallee
	}
	return nil
}

var errUnsupportedCallee = errors.New("a callee of a shape this test does not name")

// patternNamesCall decides, without consulting the scanner, whether a call name is one the
// patterns claim to catch: the call name is matched against each pattern with the
// parenthesis dropped, the same shape the pattern is written in.
func patternNamesCall(name string) bool {
	for _, pat := range deletionPatterns {
		p := strings.ReplaceAll(pat, " ", "")
		p = strings.TrimSuffix(p, "(")
		if p == "" {
			continue
		}
		if strings.HasSuffix(name, p) || strings.HasSuffix(name, strings.TrimPrefix(p, "syscall.")) ||
			strings.HasSuffix(name, strings.TrimPrefix(p, "os.")) {
			return true
		}
	}
	return false
}

// TestMatchLineNamesTheLineOfTheCall pins what the guard says when it says "line N". The
// window walk used to report the offset it started matching from, which is the whitespace
// in front of the call — so a call that opens a line was reported on the line above it,
// with that line quoted next to it. The report is how a person finds the call, so the line
// has to be the one holding it.
func TestMatchLineNamesTheLineOfTheCall(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "a call that opens a line",
			src:  "package main\n\nfunc f() {\n\tos.Remove(\"x\")\n}\n",
			want: 4,
		},
		{
			name: "a call in the middle of a line",
			src:  "package main\n\nfunc f() { os.Remove(\"x\") }\n",
			want: 3,
		},
		{
			// "syscall." and "Unlink(" on two lines: the match starts at the first byte
			// of the pattern, which is on the line holding "syscall.".
			name: "a call split over two lines",
			src:  "package main\n\nfunc f() {\n\tsyscall.\n\t\tUnlink(\"x\")\n}\n",
			want: 4,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hits := matchDeletionPatterns(tc.src)
			if len(hits) == 0 {
				t.Fatal("no hit at all")
			}
			for _, h := range hits {
				if h.line != tc.want {
					t.Errorf("hit %s reported on line %d, want %d (line text %q)",
						h.sample, h.line, tc.want, h.text)
				}
			}
		})
	}
}
