package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestReadmeSectionElevenMatchesTheSpecification is the machine half of the 2f gate
// line "the deviations table == section 11 of the specification". The table used to
// live in README.md under "## Deviations from `rm`"; it moved to
// docs/deviations.md when the README became a user document, and the test follows
// it. The name keeps "Readme" because the stage reports and the review log cite
// this identifier, and a citation is checked against the code.
//
// The specification is written in Russian and the table in English, so the two can
// never be compared as text, and a human comparing twenty-six rows by eye is the
// check that this project has already watched go stale once (the README recited
// "options not built yet" long after three of them were built). What can be compared
// mechanically is the thing that actually carries the promise: the set of deviations,
// and, inside each one, the references it rests on.
//
// So this asserts that both documents list the same `X-` identifiers in the same
// order, that every table row has the three columns its header promises, and that
// every `FR-`/`NFR-`/`AC-`/`D-` reference the specification row cites appears in the
// table row too. A row that drops a reference has dropped the reason the deviation
// is allowed to exist, which is exactly how an undocumented difference becomes
// permanent.
func TestReadmeSectionElevenMatchesTheSpecification(t *testing.T) {
	spec := sectionRows(t, "../docs/requirements.md", "## 11.")
	deviations := sectionRows(t, "../docs/deviations.md", "## Deviations from `rm`")
	if len(spec) == 0 {
		t.Fatal("§11 of the specification has no rows")
	}
	if len(deviations) != len(spec) {
		t.Errorf("docs/deviations.md lists %d deviations, §11 of the specification lists %d", len(deviations), len(spec))
	}
	for i, s := range spec {
		if i >= len(deviations) {
			t.Errorf("%s: no row in docs/deviations.md at this position", s.id)
			continue
		}
		r := deviations[i]
		if r.id != s.id {
			t.Errorf("row %d: docs/deviations.md has %s where §11 has %s — the two lists are out of order",
				i+1, r.id, s.id)
			continue
		}
		if strings.TrimSpace(r.deviation) == "" || strings.TrimSpace(r.reason) == "" {
			t.Errorf("%s: the docs/deviations.md row is missing its description or its reason", r.id)
		}
		// The identifiers are compared as whole identifiers, extracted from the two rows by
		// the same matcher, so FR-2 in one row cannot be satisfied by FR-2d in the other.
		deviationRefs := rowReferences(r.id + " " + r.raw)
		missing := map[string]bool{}
		for _, ref := range s.refs {
			if !deviationRefs[ref] {
				missing[ref] = true
			}
		}
		if len(missing) > 0 {
			names := make([]string, 0, len(missing))
			for ref := range missing {
				names = append(names, ref)
			}
			t.Errorf("%s: §11 rests this row on %s, the docs/deviations.md row does not mention it",
				r.id, strings.Join(sortedNames(names), ", "))
		}
	}
}

// sectionRow is one row of a deviations table.
type sectionRow struct {
	id        string
	deviation string
	reason    string
	refs      []string
	raw       string
}

var (
	rowRef   = regexp.MustCompile(`\b(?:FR|NFR|AC|D)-[0-9]+[a-z]?\b`)
	splitRow = regexp.MustCompile(`\s*\|\s*`)
)

// rowReferences lists the identifiers a row cites, using the same matcher on both sides of
// the comparison. A substring search would not do: it counts FR-2 as cited by a row that
// writes only FR-2d, and the point of the check is that a reference the specification
// leans on is really named here.
func rowReferences(raw string) map[string]bool {
	found := map[string]bool{}
	for _, ref := range rowRef.FindAllString(raw, -1) {
		found[ref] = true
	}
	return found
}

// sectionRows reads the table of rows under the section whose heading starts with the
// given prefix. The deviations table is a document a person edits, so the reader is tolerant of
// whitespace and of the escaped pipes the option lists contain (`--list\|--restore`),
// which is why the columns are taken by position from the ends rather than by a plain
// split.
func sectionRows(t *testing.T, path, heading string) []sectionRow {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var rows []sectionRow
	inSection := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "## ") {
			inSection = strings.HasPrefix(line, heading)
			continue
		}
		if !inSection {
			continue
		}
		body := strings.TrimPrefix(line, "|")
		if body == line {
			continue // not a table row
		}
		id := strings.TrimSpace(strings.SplitN(body, "|", 2)[0])
		if !strings.HasPrefix(id, "X-") {
			continue // the header row and the separator
		}
		raw := strings.TrimSuffix(body, "|")
		cells := splitUnescaped(raw)
		if len(cells) < 3 {
			t.Errorf("%s: the row has %d columns, want 3", id, len(cells))
			continue
		}
		rows = append(rows, sectionRow{
			id:        id,
			deviation: cells[1],
			reason:    cells[len(cells)-1],
			refs:      rowRef.FindAllString(id+" "+raw, -1),
			raw:       raw,
		})
	}
	return rows
}

// splitUnescaped splits a table row on the pipes that separate columns, leaving the
// escaped `\|` of an option list alone.
func splitUnescaped(s string) []string {
	var cells []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '|' {
			cells = append(cells, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return append(cells, strings.TrimSpace(s[start:]))
}

func sortedNames(names []string) []string {
	out := append([]string(nil), names...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
