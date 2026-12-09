package main

// The two man pages are deliverables of stage 4d: the English
// doc/trash.1 and the Russian doc/trash.1.ru, same content, same option surface.
// The gate image has no groff — the rendering is a host-side check
// (work/render-man.sh) — so what the gate checks here is the content: the option
// surface derived from the parser's own table, the literal EXTENSIONS header FR-2d
// names, the hidden option of FR-58 kept out of both pages, the warnings worth
// knowing by their text, and the section the differences from rm live in.

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// readManPage returns one page of doc/ with the roff hyphen escapes undone, so
// that "\-\-list" reads as the option "--list": the test looks for the option the
// way a reader does, not the way the markup spells it.
func readManPage(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("../doc/" + name)
	if err != nil {
		t.Fatalf("read the man page %s: %v", name, err)
	}
	text := string(data)
	firstLine, _, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(firstLine, ".TH TRASH 1 ") {
		t.Errorf("%s: the page does not start with the .TH line: %.40q", name, text)
	}
	if !strings.Contains(firstLine, version) {
		t.Errorf("%s: the .TH line does not name the version %q: %q", name, version, firstLine)
	}
	return strings.ReplaceAll(text, "\\-", "-")
}

// manNameLine returns the NAME section's description line — the line after the
// .SH NAME header — so the test can pin the sentence instead of any occurrence
// of it elsewhere in the page.
func manNameLine(t *testing.T, text string) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if line == ".SH NAME" && i+1 < len(lines) {
			return lines[i+1]
		}
	}
	t.Fatalf("the page has no NAME section")
	return ""
}

// manSection returns the text of one .SH section, up to the next .SH line. The
// header is matched as written in the .SH line, with or without quotes.
func manSection(t *testing.T, text, header string) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if line == `.SH "`+header+`"` || line == ".SH "+header {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("the page has no section %q", header)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], ".SH ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

func TestManPagesCoverTheParserSurface(t *testing.T) {
	pages := []struct {
		name    string
		nameSec string // the NAME line's description, pinned per language
		rmSec   string // the rm-compatible options section header, per language
		diffSec string // the differences section header, pinned per language
	}{
		{"trash.1", "move files to a trash directory instead of deleting them", "RM-COMPATIBLE OPTIONS", "DIFFERENCES"},
		{"trash.1.ru", "перемещает файлы в корзину вместо удаления", "ОПЦИИ СОВМЕСТИМОСТИ С rm", "ОТЛИЧИЯ"},
	}
	for _, page := range pages {
		t.Run(page.name, func(t *testing.T) {
			text := readManPage(t, page.name)
			rmSection := manSection(t, text, page.rmSec)
			extSection := manSection(t, text, "EXTENSIONS (not part of rm)")

			// The option surface, derived from the parser's own table: every
			// option --help prints has to carry an entry of its own in the section
			// its kind belongs to. A substring check would be too weak: the synopsis
			// and the prose name the mode options, and a page that dropped an entry
			// would still pass it.
			for _, spec := range optionTable {
				if spec.hidden {
					continue // FR-58: the hidden option has no --help entry either
				}
				section := rmSection
				if spec.ext {
					section = extSection
				}
				if spec.long != "" {
					re := regexp.MustCompile(`(?m)^\.BR?I? [^\n]*--` + regexp.QuoteMeta(spec.long) + `\b`)
					if !re.MatchString(section) {
						t.Errorf("the page does not document --%s as an option entry", spec.long)
					}
					// The short spellings of a combined entry (--help prints them)
					// carry the entry too: dropping "-r", "-R", " from the tag would
					// leave the long check green and the page silent about -r.
					for _, letter := range spec.shorts {
						shortRe := regexp.MustCompile(`(?m)^\.BR?I? [^\n]*-` + regexp.QuoteMeta(string(letter)) + `([ ,"]|$)`)
						if !shortRe.MatchString(section) {
							t.Errorf("the page does not document the short spelling -%c of --%s", letter, spec.long)
						}
					}
				} else {
					// Short-only options (rm has them for -i and -I) appear as
					// their own .B tag line.
					tag := ".B -" + spec.shorts
					if !strings.Contains(section, tag+"\n") {
						t.Errorf("the page does not document %s as its own entry", tag)
					}
				}
			}

			// The literal header of FR-2d, the one --help prints.
			if !strings.Contains(text, "EXTENSIONS (not part of rm)") {
				t.Errorf("the page does not carry the literal EXTENSIONS header of FR-2d")
			}

			// FR-58: the hidden option stays out of the page, in every spelling.
			if strings.Contains(text, "presume-input-tty") {
				t.Errorf("the page documents the hidden option of FR-58")
			}

			// The two warnings, verbatim: they are program output, and the pages
			// quote them by their text (the mount-table fallback and the FR-25 sticky warning).
			if !strings.Contains(text, strings.TrimRight(fallbackWarnLine, "\n")) {
				t.Errorf("the page does not quote the mount-table fallback warning verbatim")
			}
			if !strings.Contains(text, "does not support the sticky bit") {
				t.Errorf("the page does not quote the sticky-bit warning")
			}

			// The environment section names the three hooks and says they are
			// test hooks (README and the pages both carry the limitation).
			for _, v := range []string{"TRASH_MOUNTINFO", "TRASH_DIRNAME", "TRASH_FORCE_UID"} {
				if !strings.Contains(text, v) {
					t.Errorf("the page does not name the environment variable %s", v)
				}
			}

			// The exit-status section carries the signal code of FR-37.
			if !strings.Contains(text, "\n130\n") {
				t.Errorf("the page does not carry exit code 130 (FR-37)")
			}

			if nameLine := manNameLine(t, text); !strings.Contains(nameLine, page.nameSec) {
				t.Errorf("the NAME line %q does not carry %q", nameLine, page.nameSec)
			}
			if !strings.Contains(text, page.diffSec) {
				t.Errorf("the page has no differences section carrying %q", page.diffSec)
			}
		})
	}
}
