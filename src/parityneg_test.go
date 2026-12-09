package main

import "testing"

// The negative half of the AC-3 rule set. The rules themselves are in
// parityrules_test.go; what lives here is the part that shows each of them stops
// where its row of §11 stops, since a rule that accepts anything turns AC-3 into a
// check of exit codes and nothing else.

var specRowPairs = []struct {
	name string
	dev  string
	args []string
	want string
	got  string
}{
	{"X-12 question about an inaccessible directory", "X-12", []string{"-i", "-d", "d"},
		"rm: attempt removal of inaccessible directory 'd'? ",
		"trash: cannot move 'd': Permission denied\n"},
	{"X-14 the refusal names the operand, not the child", "X-14", []string{"-f", "-r", "d"},
		"rm: cannot remove 'd/f': Permission denied\n",
		"trash: cannot move 'd': Permission denied\n"},
	{"X-19 a trailing slash after a file is moved, not refused", "X-19", []string{"f/"},
		"rm: cannot remove 'f/': Not a directory\n", ""},
	{"X-20 no question for an operand already refused", "X-20", []string{"-i", "/proc/kcore"},
		"rm: remove write-protected regular file '/proc/kcore'? ",
		"trash: cannot move '/proc/kcore': pseudo filesystem 'proc' is not supported\n"},
	{"X-21 a question with nowhere to go", "X-21", []string{"-i", "f"},
		"", "trash: write /dev/stderr: no space left on device\n"},
	// X-22, measured byte for byte against rm 9.11 and this build (2026-12-02): the
	// file-name half is identical, the command half differs — rm re-quotes the name in
	// pieces (`./'-a'$'\t''b'`), we keep the raw tab inside one quote (`./'-a<TAB>b'`),
	// which is what `sh-quote` produces and what a shell reads back as the same file.
	{"X-22 the hint quotes non-printable bytes as they are", "X-22", []string{"-a\tb"},
		"Try 'rm ./'-a'$'\\t''b'' to remove the file '-a'$'\\t''b'.\n",
		"Try 'trash ./'-a\tb'' to remove the file '-a'$'\\t''b'.\n"},
}

// TestAC3StreamRulesRefuseWrongShapes is the same negative demand for the two
// rules that read a whole stream. Both of them are allowed to change the number
// of lines, so a rule that accepted anything here would let a wrong line count
// through the comparison unnoticed.
func TestAC3StreamRulesRefuseWrongShapes(t *testing.T) {
	abbrevCase := &parityCase{baselineCase: &baselineCase{args: []string{"--no-pre", "."}}}
	abbrev := "rm: you may not abbreviate the --no-preserve-root option\n"

	for _, tc := range []struct {
		name      string
		pc        *parityCase
		want, got string
		claim     bool // whether a stream rule is expected to claim the pair
		ok        bool // and whether it is expected to accept the answer
	}{
		{"help answered with usage and extensions", nil,
			"Usage: rm [OPTION]... [FILE]...\n", "Usage: trash [OPTION]... [FILE]...\nEXTENSIONS (not part of rm)\n", true, true},
		{"help answered without the extension block", nil,
			"Usage: rm [OPTION]... [FILE]...\n", "Usage: trash [OPTION]... [FILE]...\n", true, false},
		{"version answered with our banner", nil,
			"rm (GNU coreutils) 9.11\n", "trash (linux-trash) " + version + "\nLicense GPLv3+: GNU GPL version 3.\n", true, true},
		{"version answered without the license", nil,
			"rm (GNU coreutils) 9.11\n", "trash (linux-trash) " + version + "\n", true, false},
		{"version answered with the other program's name", nil,
			"rm (GNU coreutils) 9.11\n", "rm (linux-trash) " + version + "\nLicense GPLv3\n", true, false},
		{"a diagnostic is not a banner", nil,
			"rm: cannot remove 'f': Is a directory\n", "Usage: trash [OPTION]... [FILE]...\nEXTENSIONS (not part of rm)\n", false, false},
		{"abbreviate answered with the parse error and try-help", abbrevCase, abbrev,
			"trash: unrecognized option '--no-pre'\nTry 'trash --help' for more information.\n", true, true},
		{"abbreviate answered without the try-help line", abbrevCase, abbrev,
			"trash: unrecognized option '--no-pre'\n", true, false},
		{"abbreviate answered with the wrong option name", abbrevCase, abbrev,
			"trash: unrecognized option '--no-preserve'\nTry 'trash --help' for more information.\n", true, false},
		{"an ordinary option error is not the abbreviate case", abbrevCase,
			"rm: unrecognized option '--bogus'\n", "trash: unrecognized option '--bogus'\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := tc.pc
			if pc == nil {
				pc = &parityCase{baselineCase: &baselineCase{Case: tc.name}}
			}
			claimed, why := "", ""
			for _, r := range parityRules {
				if r.stream == nil {
					continue
				}
				var c bool
				c, why = r.stream(pc, []byte(tc.want), []byte(tc.got))
				if c {
					claimed = r.id
					break
				}
			}
			if (claimed != "") != tc.claim {
				t.Fatalf("claimed by %q, want claimed=%v", claimed, tc.claim)
			}
			if tc.claim && (why == "") != tc.ok {
				t.Errorf("rule %s said %q; accepting it here is the shape the rule must refuse", claimed, why)
			}
		})
	}
}

// TestAC3SpecRowsWithoutRulesHaveNoRule is the negative test the absence of those
// rules demands: the rule table claims none of those rows, and nothing in the rule
// table explains a pair shaped like one of them.
func TestAC3SpecRowsWithoutRulesHaveNoRule(t *testing.T) {
	for _, row := range specRowPairs {
		for _, r := range parityRules {
			if r.dev == row.dev {
				t.Errorf("rule %s claims %s, a row the corpus does not exercise", r.id, row.dev)
			}
		}
	}
	for _, tc := range specRowPairs {
		t.Run(tc.name, func(t *testing.T) {
			pc := &parityCase{baselineCase: &baselineCase{Case: tc.name, args: tc.args}}
			if rule, why := pc.explainLine("stderr", tc.want, tc.got); why == "" {
				t.Errorf("%s was explained by %v; %s has no rule, so no rule may cover it", tc.name, rule, tc.dev)
			}
		})
	}
}
