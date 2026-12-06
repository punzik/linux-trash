package main

import (
	"strings"
	"testing"
)

// The mutations of the ioctl request word: the same syscall number, a different
// operation. These live apart from the destructive-call bypasses because the guard
// failure here is not an unlisted call but an argument that no rule used to read.
func TestSyscallDisciplineGuardFailsOnRequestWordBypasses(t *testing.T) {
	for _, tc := range []bypassCase{
		{
			name: "the ioctl request changed to one that writes",
			// TCGETS is 0x5401; 0x5402 is TCSETS, which overwrites the terminal's
			// attributes from the caller's buffer. Same syscall number, same-looking
			// call site, different operation — this is the case the audit of a
			// request word exists for.
			patch: func(s string) string {
				return strings.Replace(s, "const tcgetsRequest = 0x5401", "const tcgetsRequest = 0x5402", 1)
			},
			ruleText: "want 0x5401 (TCGETS",
		},
		{
			name: "the ioctl request replaced by a literal",
			patch: func(s string) string {
				return strings.Replace(s, "uintptr(tcgetsRequest)", "uintptr(0x5402)", 1)
			},
			ruleText: "want the identifier tcgetsRequest",
		},
		{
			name: "the ioctl request name shadowed by a local",
			patch: func(s string) string {
				return strings.Replace(s,
					"func isTerminal(fd int) bool {\n",
					"func isTerminal(fd int) bool {\n\tvar tcgetsRequest uintptr = 0x5402\n", 1)
			},
			ruleText: "is redeclared locally",
		},
	} {
		// Subtests, and in parallel: the same trade as TestSyscallDisciplineGuard-
		// FailsOnBypasses — a case costs one type-check of the program copy, and the
		// cases share nothing but the locked importer.
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}
