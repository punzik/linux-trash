package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"testing"
)

// The rules in syscalldiscipline_test.go are only worth trusting if they fail on
// code that dodges them. Each case below is a way a later change could reach a
// rename that overwrites, or an unlink, while the guard stays green. The rule runs
// against a copy of the sources in a scratch directory, so the repository is never
// modified.
//
// Every case is asserted twice: the violation must come from the rule the case is about,
// matched by its wording (any other complaint makes the test green without proving anything),
// and the copy must type-check — that is what makes it a program rather than a syntax error the
// tool could not have run. A case that only produces "type check:" messages fails here.

func TestSyscallDisciplineGuardFailsOnBypasses(t *testing.T) {
	// A rename issued in another file and split over lines, so that a line-based
	// scan would not see the call and the missing flag together.
	splitCall := "package main\n\n" +
		"import (\n\t\"syscall\"\n\t\"unsafe\"\n)\n\n" +
		"func sneakySplit(dirFD int, old, new string) {\n" +
		"\top, _ := syscall.BytePtrFromString(old)\n" +
		"\tnp, _ := syscall.BytePtrFromString(new)\n" +
		"\t_, _, _ = syscall.Syscall6(\n" +
		"\t\tsysRenameat2,\n" +
		"\t\tuintptr(dirFD), uintptr(unsafe.Pointer(op)), uintptr(dirFD),\n" +
		"\t\tuintptr(unsafe.Pointer(np)), 0, 0)\n}\n"

	// A rename issued through a value of a locally declared function type. The
	// callee is not spelled "syscall.Syscall6" anywhere, and the syscall number is a
	// bare literal, so a rule that matches either spelling misses it (R3-1).
	namedTypeAlias := "package main\n\n" +
		"import (\n\t\"syscall\"\n\t\"unsafe\"\n)\n\n" +
		"type rawSix func(a0, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)\n\n" +
		"var issue rawSix = syscall.Syscall6\n\n" +
		"func sneakyAlias(dirFD int, old, new string) {\n" +
		"\top, _ := syscall.BytePtrFromString(old)\n" +
		"\tnp, _ := syscall.BytePtrFromString(new)\n" +
		"\t_, _, _ = issue(316, uintptr(dirFD), uintptr(unsafe.Pointer(op)), uintptr(dirFD),\n" +
		"\t\tuintptr(unsafe.Pointer(np)), 0, 0)\n}\n"

	// The same entry point reached through reflect: no call syntax at all.
	reflectCall := "package main\n\n" +
		"import (\n\t\"reflect\"\n\t\"syscall\"\n)\n\n" +
		"func sneakyReflect() {\n" +
		"\t_ = reflect.ValueOf(syscall.Syscall6).Call(\n" +
		"\t\t[]reflect.Value{reflect.ValueOf(uintptr(316))})\n}\n"

	// A plain rename, which overwrites its destination. The number is a real one
	// exported by the syscall package, so only a rule that knows what a rename does
	// can refuse it (FR-30).
	plainRename := "package main\n\nimport \"syscall\"\n\n" +
		"func sneakyRename(fd int, old, new string) {\n" +
		"\t_, _, _ = syscall.Syscall6(syscall.SYS_RENAMEAT, uintptr(fd), 0, uintptr(fd), 0, 0, 0)\n}\n"

	// An unlink split across two lines: valid Go, and no single line contains the
	// name (R3-2).
	splitUnlink := "package main\n\nimport \"syscall\"\n\n" +
		"func sneakyUnlink(p string) error {\n\treturn syscall.\n\t\tUnlink(p)\n}\n"

	// Destructive access expressed as a number instead of a named flag: O_TRUNC is
	// 0o1000 and O_WRONLY|O_CREAT is 0o1002, and no text rule can see either.
	numericFlags := "package main\n\nimport \"os\"\n\n" +
		"func sneakyFlags(p string) {\n\tf, _ := os.OpenFile(p, 0o1002, 0)\n\t_ = f\n}\n"

	// A link editor pragma binds a function to a symbol no call site names.
	linknamePragma := "package main\n\nimport _ \"unsafe\"\n\n" +
		"//go:linkname sneakyRename syscall.Rename\n\n" +
		"func sneakyRename(old, new string) int\n"

	// A declaration in a file the host build constraints hide. It contains no call,
	// so only a rule about what a hidden file is allowed to declare can see it.
	hiddenDeclarations := "//go:build linux && ppc64\n\npackage main\n\nimport \"syscall\"\n\n" +
		"type rawSix func(a0, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)\n\n" +
		"var sneakyIssue rawSix = syscall.Syscall6\n"

	// A second package: the type-checked rules look at one package, so a destructive
	// call in a subdirectory would be invisible to them (R3-3).
	subPackage := "package killit\n\nimport \"syscall\"\n\n" +
		"func Del(p string) error { return syscall.Unlink(p) }\n"

	// A string literal containing "//" used to make the rest of the line invisible
	// to the textual half, because comment stripping searched for "//" in the raw
	// text (R4-1).
	commentLookalike := "package main\n\n" +
		"import \"syscall\"\n\n" +
		"func sneakyLookalike(p string) error {\n" +
		"\t_ = \"http://example.invalid/\"\n" +
		"\treturn syscall.Unlink(p)\n}\n"

	// The same destructive mode hidden behind a name: the text contains no O_TRUNC,
	// so only a rule that evaluates the value sees it (R4-2).
	namedDestructiveFlags := "package main\n\n" +
		"import \"os\"\n\n" +
		"const sneakyFlag = 0o1002\n\n" +
		"func sneakyNamedFlags(p string) {\n" +
		"\tf, _ := os.OpenFile(p, sneakyFlag, 0)\n" +
		"\t_ = f\n}\n"

	// The raw route the engine uses for directories: nothing about SYS_OPENAT says the
	// file will be truncated, and the number alone cleared every earlier rule (R5-1).
	rawOpenTrunc := "package main\n\n" +
		"import (\"syscall\"\n\t\"unsafe\")\n\n" +
		"func sneakyRawOpen(dirFD int, p string) {\n" +
		"\ts, _ := syscall.BytePtrFromString(p)\n" +
		"\tsyscall.Syscall6(syscall.SYS_OPENAT, uintptr(dirFD), uintptr(unsafe.Pointer(s)),\n" +
		"\t\t0o1002, 0o600, 0, 0)\n}\n"

	// syscall.Creat's second argument is permissions, not flags: a rule that treats
	// it as a flag word reads 0o600 as if it contained O_EXCL and reports something
	// that no allow-list can honestly describe (R6-1). The name is what makes the call
	// destructive, so the textual half has to be the one that reports it.
	creatPermissions := "package main\n\n" +
		"import \"syscall\"\n\n" +
		"func sneakyCreat(p string) {\n" +
		"\t_, _ = syscall.Creat(p, 0o600)\n}\n"

	// The flags rule looks at calls to known functions, so an alias is enough to make
	// a destructive open invisible: this is R2-1 again, one layer up (R7-2).
	aliasedOpen := "package main\n\n" +
		"import \"syscall\"\n\n" +
		"const indexMode = syscall.O_WRONLY\n\n" +
		"var open = syscall.Open\n\n" +
		"func sneakyOpen(p string) { _, _ = open(p, indexMode, 0o600) }\n"

	// The textual half recognises a call by the spelling at the call site, and five of
	// its patterns end in "(", so naming a destructive function without calling it hides
	// the call completely. syscall.Creat is the sharpest case because the document says
	// the textual half covers it (R8-1).
	aliasedDestructive := "package main\n\n" +
		"import (\n\t\"os\"\n\t\"syscall\"\n)\n\n" +
		"var create = os.Create\n" +
		"var creat = syscall.Creat\n\n" +
		"func sneakyAliasCreate(p string) { f, _ := create(p); _ = f }\n" +
		"func sneakyAliasCreat(p string) { _, _ = creat(p, 0o600) }\n"

	// The number of a raw call was matched by spelling, so a local variable wearing
	// the name of an allow-listed constant passed the allow-list and skipped the layout
	// audit entirely — an unlink at a hand-written number, with the guard green (R9-1).
	shadowedNumber := "package main\n\n" +
		"import (\n\t\"syscall\"\n\t\"unsafe\"\n)\n\n" +
		"func sneakyShadowedNumber(name string) error {\n" +
		"\tsysFstatAt := uintptr(87)\n" +
		"\tp, _ := syscall.BytePtrFromString(name)\n" +
		"\t_, _, e := syscall.Syscall(sysFstatAt, uintptr(unsafe.Pointer(p)), 0, 0)\n" +
		"\treturn e\n}\n"

	// A method value: the textual patterns need ".Remove(" with the parenthesis, so
	// taking the method into a variable and calling that is invisible to them, and it
	// is the form the alias rule has to catch (R9-2).
	methodValue := "package main\n\n" +
		"import \"os\"\n\n" +
		"func sneakyMethodValue(r *os.Root, n string) error {\n" +
		"\trm := r.Remove\n" +
		"\treturn rm(n)\n}\n"

	otherFileRef := "package main\n\nvar alsoKnows = sysRenameat2\n"

	numericNumber := "package main\n\nimport \"syscall\"\n\n" +
		"func sneakyNumeric() {\n\t_, _, _ = syscall.Syscall6(316, 0, 0, 0, 0, 0, 0)\n}\n"

	for _, tc := range []bypassCase{
		{
			name: "second renameat2 call without the flag", file: "extra.go", text: splitCall,
			ruleText: "want it in sys_linux.go",
		},
		{
			// A second literal-0 swap in the primitive file must be caught by the count, not by placement (D3-35).
			name:     "a second literal-0 renameat2 inside sys_linux.go",
			ruleText: "want at most one",
			patch: func(text string) string {
				return text + "\nfunc sneakySecondSwap(dirFD int, old, new string) error {\n\top, _ := syscall.BytePtrFromString(old)\n\tnp, _ := syscall.BytePtrFromString(new)\n\t_, _, errno := syscall.Syscall6(sysRenameat2, uintptr(dirFD), uintptr(unsafe.Pointer(op)), uintptr(dirFD), uintptr(unsafe.Pointer(np)), 0, 0)\n\treturn errno\n}\n"
			},
		},
		{
			name: "renameat2 referenced from another file", file: "extra.go", text: otherFileRef,
			ruleText: "only sys_linux.go and sysnum_*.go may know it",
		},
		{
			name: "numeric syscall number instead of the named constant", file: "extra.go", text: numericNumber,
			ruleText: "raw syscall call with the numeric literal",
		},
		{
			name:     "rename issued through a value of a locally declared function type",
			file:     "extra.go",
			text:     namedTypeAlias,
			ruleText: "never aliased",
		},
		{
			name:     "syscall entry point reached through reflect",
			file:     "extra.go",
			text:     reflectCall,
			ruleText: "never aliased",
		},
		{
			name:     "plain renameat, which overwrites the destination",
			file:     "extra.go",
			text:     plainRename,
			ruleText: "a rename that can overwrite an existing destination",
		},
		{
			name:     "unlink written across two lines",
			file:     "extra.go",
			text:     splitUnlink,
			ruleText: "matches \"syscall.Unlink\"",
		},
		{
			name:     "destructive open flags written as a number",
			file:     "extra.go",
			text:     numericFlags,
			ruleText: "open flags written as the literal 0o1002",
		},
		{
			name:     "raw openat with destructive flags",
			file:     "extra.go",
			text:     rawOpenTrunc,
			ruleText: "open flags written as the literal 0o1002",
		},
		{
			name:     "open reached through an aliased function value",
			file:     "extra.go",
			text:     aliasedOpen,
			ruleText: "is named but not called directly",
		},
		{
			name:     "destructive method taken as a value",
			file:     "extra.go",
			text:     methodValue,
			ruleText: "is named but not called directly",
		},
		{
			name:     "syscall number hidden behind a local of the same name",
			file:     "extra.go",
			text:     shadowedNumber,
			ruleText: "redeclared locally",
		},
		{
			name:     "destructive functions held as values",
			file:     "extra.go",
			text:     aliasedDestructive,
			ruleText: "is named but not called directly",
		},
		{
			name:     "syscall.Creat reported by its name, not by its mode argument",
			file:     "extra.go",
			text:     creatPermissions,
			ruleText: "matches \"syscall.Creat(\"",
		},
		{
			name:     "destructive open flags behind a named constant",
			file:     "extra.go",
			text:     namedDestructiveFlags,
			ruleText: "open flags evaluate to O_RDWR|O_TRUNC",
		},
		{
			name:     "destructive call after a string that looks like a comment",
			file:     "extra.go",
			text:     commentLookalike,
			ruleText: "matches \"syscall.Unlink\"",
		},
		{
			// The primitive file is where the raw entry points may be *called*, not
			// where they may be held: reflect.ValueOf(syscall.Syscall6) there reaches a
			// rename with no flags at all (R4-3).
			name: "syscall entry point reached by reflect inside the primitive file",
			patch: func(s string) string {
				// Anchored on the import keyword rather than on the first import:
				// this file has acquired other imports since the case was written, and
				// a patch that silently stops applying turns a real bypass into a
				// "does not type-check" message that looks like a fixture problem.
				s = strings.Replace(s, "import (\n", "import (\n\t\"reflect\"\n", 1)
				return strings.Replace(s,
					"\tif !archSupportsSyscalls {",
					"\t_ = reflect.ValueOf(syscall.Syscall6)\n\tif !archSupportsSyscalls {", 1)
			},
			ruleText: "used as a value even inside sys_linux.go",
		},
		{
			name:     "link editor pragma into syscall.Rename",
			file:     "extra.go",
			text:     linknamePragma,
			ruleText: "link editor pragma",
		},
		{
			name:     "declarations in a file hidden by build constraints",
			file:     "sysnum_extra_ppc64.go",
			text:     hiddenDeclarations,
			ruleText: "other than an import or a constant",
		},
		{
			name: "destructive call in a second package",
			file: filepath.Join("killit", "kill.go"),
			text: subPackage,
			// The nested file is refused for being nested, before its package clause
			// even matters: a `package main` in there would otherwise slip past a rule
			// that only looks for a foreign package name (R7-4).
			ruleText: "a .go file in a subdirectory",
		},
		{
			name: "the no-replace name shadowed by a local variable",
			// The copy must still compile, so the shadowing declaration is a real
			// local of the right type placed at the top of the primitive function.
			patch: func(s string) string {
				return strings.Replace(s,
					"func renameNoReplace(oldDirFD int, oldName string, newDirFD int, newName string) error {\n",
					"func renameNoReplace(oldDirFD int, oldName string, newDirFD int, newName string) error {\n"+
						"\tvar renameNoreplace uintptr = 1\n", 1)
			},
			ruleText: "is not the package-level constant",
		},
		{
			name: "the no-replace constant redefined",
			patch: func(s string) string {
				return strings.Replace(s, "\trenameNoreplace = 1", "\trenameNoreplace = 2", 1)
			},
			ruleText: "want 1 (RENAME_NOREPLACE from linux/fs.h)",
		},
	} {
		// A case costs one type-check of the program copy, and there are twenty-odd of
		// them, so the wall time of this test was the number of cases times that cost.
		// The cases are independent — each fixture a directory of its own — and share
		// only the importer, which locks for it (see guardImporter).
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// bypassCase is one way to break the rule from inside a program that still compiles.
// The mutation is applied to a copy of the real sources, which is what makes these
// tests about the guard rather than about a fixture that only looks like the program.
type bypassCase struct {
	name     string
	file     string
	text     string
	patch    func(string) string
	ruleText string
}

func (tc bypassCase) run(t *testing.T) {
	dir := t.TempDir()
	// The tests run inside src/, so the sources of the program are the .go files
	// of the current directory.
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	copied, patched := 0, false
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if tc.patch != nil && filepath.Base(src) == "sys_linux.go" {
			text = tc.patch(text)
			if text == string(data) {
				t.Fatalf("%s: the patch did not change sys_linux.go, so the test is stale", tc.name)
			}
			patched = true
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		copied++
	}
	if copied == 0 {
		t.Fatalf("%s: no sources copied, the check would pass vacuously", tc.name)
	}
	if tc.patch != nil && !patched {
		t.Fatalf("%s: sys_linux.go was not found to patch", tc.name)
	}
	if tc.file != "" {
		path := filepath.Join(dir, tc.file)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v := syscallDisciplineViolations(t, dir)
	if len(v) == 0 {
		t.Errorf("%s: the guard accepted it, want a violation", tc.name)
		t.FailNow() // the case is decided by the failure above
	}
	// The copy has to be a program: a mutation that merely fails to type-check
	// would produce "violations" that say nothing about the guard, and a case that
	// does both would pass on the strength of the real violation while proving
	// nothing (R4-8). So any type error fails the case, whatever else was found.
	if bad := violationsWithPrefix(v, "type check:"); len(bad) > 0 {
		t.Errorf("%s: the copy does not type-check, so it is not a program:\n  %s",
			tc.name, strings.Join(bad, "\n  "))
		t.FailNow() // the case is decided by the failure above
	}
	matched := false
	for _, x := range v {
		if strings.Contains(x, tc.ruleText) {
			matched = true
			t.Logf("%s -> %s", tc.name, x)
		}
	}
	if !matched {
		t.Errorf("%s: reported %v, want a violation containing %q", tc.name, v, tc.ruleText)
	}
}

// violationsWithPrefix returns the violations whose message starts with prefix.
func violationsWithPrefix(v []string, prefix string) []string {
	var out []string
	for _, x := range v {
		if strings.HasPrefix(x, prefix) {
			out = append(out, x)
		}
	}
	return out
}

// exprString renders an expression for a violation message.
func exprString(e ast.Expr) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, token.NewFileSet(), e); err != nil {
		return fmt.Sprintf("%T", e)
	}
	return b.String()
}

// TestGuardAcceptsLegitimateOpens is the negative control for the rules above: a file
// that opens and creates things the legal way must produce no violation at all.
// Without it, a rule that simply reports everything looks identical to a rule that
// reports the right things, and the only way out of a false positive is an allow-list
// entry (R5-4).
func TestGuardAcceptsLegitimateOpens(t *testing.T) {
	const legit = "package main\n\n" +
		"import (\n\t\"io\"\n\t\"os\"\n\t\"syscall\"\n)\n\n" +
		"var _ = io.Copy\n\n" +
		"func honestTemp(dir string) *os.File {\n" +
		"\tf, err := os.CreateTemp(dir, \"index-*.tmp\")\n" +
		"\tif err != nil {\n\t\treturn nil\n\t}\n" +
		"\treturn f\n}\n\n" +
		"func honestWrap(fd uintptr, name string) *os.File {\n" +
		"\treturn os.NewFile(fd, name)\n}\n\n" +
		"func honestOpen(path string) (*os.File, error) {\n" +
		"\treturn os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY, 0)\n}\n\n" +
		"func honestRead(path string) (int, error) {\n" +
		"\treturn syscall.Open(path, syscall.O_RDONLY, 0)\n}\n"

	dir := t.TempDir()
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	copied := 0
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), data, 0o600); err != nil {
			t.Fatal(err)
		}
		copied++
	}
	// An empty copy would turn the assertion below into a fact about an empty directory
	// rather than about this program, and a test that cannot fail is worse than none.
	if copied == 0 {
		t.Fatal("no sources copied, the check would pass vacuously")
	}
	if err := os.WriteFile(filepath.Join(dir, "legit.go"), []byte(legit), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := syscallDisciplineViolations(t, dir); len(v) != 0 {
		t.Errorf("legitimate code reported %d violations, want none:\n  %s",
			len(v), strings.Join(v, "\n  "))
	}
	// The textual half asks the allow-list question rather than "are there hits": since 3c
	// the program legitimately holds the two unlinkat primitives of --purge, and a control
	// that reported them could not stay green without an exemption of its own.
	if h := unexcusedDeletionHits(t, dir); len(h) != 0 {
		t.Errorf("legitimate code reported hits the allow-list does not excuse: %v", h)
	}
}
