package main

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// This file holds the second half of the AC-24 guard: the rename rule. A rename is
// destructive unless it refuses an existing destination (FR-30), so the check
// resolves identifiers on a type-checked package instead of matching text, and it
// is pointed at deliberately broken copies of these sources to prove that it fails
// when it should (NFR-4). The textual half lives in unlinkguard_test.go.

// TestRenameIsAlwaysNoreplace proves the half of AC-24 that the textual scan
// cannot see: renameat2 is the one primitive here that is not destructive only
// because of the flag it passes (FR-30). A rename without RENAME_NOREPLACE
// overwrites the destination, which is the data loss this whole file exists to
// prevent.
//
// The check is syntactic rather than textual, because a text scan is easy to
// defeat: the call can be split over lines, the flag can be shadowed by a local
// variable, and the syscall number can be written as a bare literal. So this
// parses the package and asserts, on the syntax tree:
//
//   - exactly one call passes sysRenameat2 with the no-replace flag, in sys_linux.go,
//     its flags argument the identifier renameNoreplace. At most one further call
//     passes it with the flag word as the literal 0 (the compaction swap of FR-45,
//     D3-35, in sys_linux.go too); a third call site or other flags: violation;
//   - renameNoreplace is declared once, as a constant equal to 1, and is never
//     assigned or shadowed anywhere, so the identifier cannot mean anything else;
//   - sysRenameat2 is referenced only in sys_linux.go and in the sysnum_*.go files
//     that define it;
//   - no raw syscall call uses a numeric literal for the syscall number, which
//     closes the "Syscall6(316, ...)" route around the previous rules.
func TestRenameIsAlwaysNoreplace(t *testing.T) {
	if v := syscallDisciplineViolations(t, "."); len(v) != 0 {
		for _, x := range v {
			t.Error(x)
		}
	}
}

// syscallDisciplineViolations is the rule behind TestRenameIsAlwaysNoreplace,
// factored out so that it can be pointed at a mutated copy of the sources: a guard
// that has never been seen to fail is not evidence (AC-24).
//
// The rule is checked on the type-checked package rather than on text, because
// "which object does this identifier denote" is exactly the question a text scan
// cannot answer: the no-replace flag can be shadowed by a local variable of the
// same name, and the call can be split over lines. On the syntax tree it is also
// impossible to see a numeric syscall number written as a bare literal.
//
// So, per package:
//
//   - exactly one call passes sysRenameat2 to a raw syscall function, it is in
//     sys_linux.go, and its flags argument denotes the package-level constant
//     renameNoreplace, whose value must be 1 (RENAME_NOREPLACE, linux/fs.h);
//   - sysRenameat2 is denoted only inside sys_linux.go and the sysnum_*.go files
//     that define it;
//   - no raw syscall call uses a numeric literal for the syscall number, which
//     closes the "Syscall6(316, ...)" route around the rule above.
func syscallDisciplineViolations(t *testing.T, dir string) []string {
	t.Helper()
	fset := token.NewFileSet()

	// The textual half of AC-24 belongs to the same static check: a destructive call
	// is a violation wherever it appears, and one half must not be able to hide a
	// bypass behind the other half's approval.
	var violations []string
	hits, err := scanForDeletions(dir)
	if err != nil {
		return []string{fmt.Sprintf("deletion scan: %v", err)}
	}
	keys := make([]string, 0, len(hits))
	byKey := map[string]deletionSite{}
	for _, h := range hits {
		keys = append(keys, h.key())
		byKey[h.key()] = h
	}
	for _, k := range notAllowed(keys, deletionAllowed) {
		h := byKey[k]
		violations = append(violations, fmt.Sprintf(
			"%s:%d: %q matches %q and %s is not allow-listed (FR-30, NFR-4, AC-24)",
			h.file, h.line, h.text, h.sample, k))
	}
	// An allow-list entry that matches nothing is a stale exemption that the next
	// stage will inherit and trust, so it fails here rather than quietly (R5-2).
	violations = append(violations, allowListIsExact(keys, deletionAllowed)...)

	// The per-architecture files are selected with the real build constraints:
	// parser.ParseDir ignores them, and type-checking amd64 and arm64 numbers
	// together would fail before the rule is even applied.
	ctx := build.Default
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{fmt.Sprintf("read %s: %v", dir, err)}
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var astFiles []*ast.File
	for _, name := range names {
		// The exception is keyed on importing "testing", not on the suffix: a file
		// named *_test.go that imports nothing of the sort is program code that the
		// name would otherwise hide from every rule here (R5-5).
		if isTestFile(filepath.Join(dir, name)) {
			continue
		}
		include, err := ctx.MatchFile(dir, name)
		if err != nil {
			return []string{fmt.Sprintf("match %s: %v", name, err)}
		}
		if !include {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return []string{fmt.Sprintf("parse %s: %v", name, err)}
		}
		if f.Name.Name != "main" {
			continue
		}
		astFiles = append(astFiles, f)
	}
	if len(astFiles) == 0 {
		return []string{fmt.Sprintf("%s: no package main files matched", dir)}
	}
	// A file the host build context hides is invisible to everything below, so the
	// set of hidden files is itself checked: it may only be the per-architecture
	// syscall number declarations, and those may not contain a call at all. Without
	// this, "sneaky_arm64.go" would pass the guard on an amd64 host while reaching
	// the arm64 build.
	seen := map[string]bool{}
	for _, f := range astFiles {
		seen[filepath.Base(fset.Position(f.Package).Filename)] = true
	}
	hidden, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return []string{fmt.Sprintf("glob %s: %v", dir, err)}
	}
	for _, path := range hidden {
		base := filepath.Base(path)
		if isTestFile(path) || seen[base] {
			continue
		}
		if !strings.HasPrefix(base, "sysnum_") {
			violations = append(violations, fmt.Sprintf(
				"%s is excluded by the build constraints of this host, so the type-based rules "+
					"cannot see it; it must be reviewed by hand and added here deliberately", base))
			continue
		}
		// A file the host cannot see must be too simple to hide anything: parse it
		// and require declarations without any call, which is all a syscall number
		// declaration is.
		hiddenFile, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			violations = append(violations, fmt.Sprintf("parse %s: %v", base, err))
			continue
		}
		for _, decl := range hiddenFile.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.IMPORT && gen.Tok != token.CONST) {
				violations = append(violations, fmt.Sprintf(
					"%s is hidden from the type-based rules by the build constraints and declares "+
						"something other than an import or a constant; only sysnum_*.go may be "+
						"hidden, and only with numbers in it", base))
				continue
			}
			// A hidden constant may only be a number or a syscall.SYS_* reference:
			// "type rawSix func(...)" plus "var issue rawSix = syscall.Syscall6" is
			// also a GenDecl, and it would smuggle a raw entry point past every rule
			// below.
			if gen.Tok == token.IMPORT {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					violations = append(violations, fmt.Sprintf("%s: hidden file has a non-value spec", base))
					continue
				}
				for _, e := range vs.Values {
					if !isNumberOrSyscallConstant(e) {
						violations = append(violations, fmt.Sprintf(
							"%s: hidden file declares %s, which is not a plain number or a "+
								"syscall.SYS_* reference", base, exprString(e)))
					}
				}
			}
		}
		hasCall := false
		ast.Inspect(hiddenFile, func(n ast.Node) bool {
			if _, ok := n.(*ast.CallExpr); ok {
				hasCall = true
			}
			return true
		})
		if hasCall {
			violations = append(violations, fmt.Sprintf(
				"%s is hidden from the type-based rules by the build constraints and contains a "+
					"call", base))
		}
	}

	info := &types.Info{
		Uses:  map[*ast.Ident]types.Object{},
		Defs:  map[*ast.Ident]types.Object{},
		Types: make(map[ast.Expr]types.TypeAndValue),
	}
	// A source that does not type-check is a source whose rename behaviour nobody
	// can read, so type errors are violations rather than a reason to skip.
	conf := types.Config{
		Importer: guardImporter(),
		Error:    func(err error) { violations = append(violations, "type check: "+err.Error()) },
	}
	typePkg, err := conf.Check("main", fset, astFiles, info)
	if err != nil {
		return violations
	}

	type callSite struct {
		pos   token.Position
		flags ast.Expr
		nr    ast.Expr
		args  []ast.Expr
	}
	var renameCalls []callSite
	var rawCalls []callSite
	// Where the flag word of renameat2 lives comes from the audited layout, not from a
	// constant kept here. Both halves of R9-1b and R10-1 were "the position is wrong and
	// nothing notices", and a rule holding its own copy of the index cannot notice the
	// audit being edited: the table claimed to be the source of truth about positions
	// while the rule read Args[5] regardless (R11-1).
	renameLayout, renameAudited := rawSyscallLayouts["sysRenameat2"]
	if !renameAudited || renameLayout.kind != "rename" || renameLayout.flagsArg < 0 {
		violations = append(violations, "rawSyscallLayouts does not give sysRenameat2 a "+
			"rename-style flag word, so the no-replace rule has no position to read and the "+
			"audit is not the source of truth it claims to be (R11-1)")
	}
	for _, f := range astFiles {
		ast.Inspect(f, func(n ast.Node) bool {
			x, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if !isRawSyscallCall(info, x) || len(x.Args) == 0 {
				return true
			}
			c := callSite{pos: fset.Position(x.Lparen), nr: x.Args[0], args: x.Args}
			if denotes(info, x.Args[0], "sysRenameat2") {
				if renameAudited && renameLayout.flagsArg >= 0 && len(x.Args) > renameLayout.flagsArg {
					c.flags = x.Args[renameLayout.flagsArg]
				}
				renameCalls = append(renameCalls, c)
				return true
			}
			rawCalls = append(rawCalls, c)
			return true
		})
	}

	// Exactly one renameat2 with the no-replace flag (FR-30), at most one with the
	// literal 0 (the compaction swap of FR-45, D3-35), both in the primitive file.
	noreplace, compactSwap := 0, 0
	for _, c := range renameCalls {
		if filepath.Base(c.pos.Filename) != "sys_linux.go" {
			violations = append(violations, fmt.Sprintf("the renameat2 call is at %s, want it in sys_linux.go", c.pos))
			continue
		}
		if isZeroLiteral(c.flags) {
			compactSwap++
			continue
		}
		noreplace++
		violations = append(violations, checkNoreplaceFlag(info, typePkg, c.flags, c.pos)...)
	}
	if noreplace != 1 {
		violations = append(violations, fmt.Sprintf("found %d renameat2 calls without the no-replace flag, want exactly one with renameNoreplace", noreplace))
	}
	if compactSwap > 1 {
		violations = append(violations, fmt.Sprintf("found %d renameat2 calls with the literal 0 flag, want at most one: the compaction swap of FR-45", compactSwap))
	}

	// The unlinkat primitives of --purge: the number is allow-listed, and what makes it
	// allowed is the flag word, so every raw call to it is audited the way the rename is
	// (unlinkflagrule_test.go holds the rule; D3-5 holds the file it belongs in).
	violations = append(violations, unlinkFlagViolations(info, typePkg, fset, astFiles)...)

	// No name the syscall rules recognise may be shadowed by a local declaration, and
	// the syscall number may only be known where it is defined. The list is derived
	// from the allow-list rather than written out, because a local
	// `sysFstatAt := uintptr(87)` — unlink on x86-64 — passed every rule while the two
	// hand-picked names were the only ones protected (R9-1).
	// The flag words of the raw calls are protected the same way: a local
	// `atRemoveDir := uintptr(0)` would keep the call site looking correct while changing
	// what it removes, exactly as a local renameNoreplace would for the rename.
	protected := map[string]bool{"renameNoreplace": true, "renameNoReplace": true, "atRemoveDir": true}
	for name := range allowedSyscallNumbers {
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			name = name[i+1:] // "syscall.SYS_OPENAT" -> the member name
		}
		protected[name] = true
	}
	// The names that carry an operation selector are protected the same way: a local
	// `tcgetsRequest := uintptr(TCSETS)` would keep the call site looking correct while
	// changing what it does.
	for _, layout := range rawSyscallLayouts {
		if layout.request != "" {
			protected[layout.request] = true
		}
	}
	for id, obj := range info.Defs {
		if obj == nil {
			continue
		}
		if !protected[obj.Name()] {
			continue
		}
		pos := fset.Position(id.Pos())
		if obj.Parent() != typePkg.Scope() {
			violations = append(violations, fmt.Sprintf(
				"%s is redeclared locally at %s; the guards cannot follow a shadowed name",
				obj.Name(), pos))
			continue
		}
		if obj.Name() != "sysRenameat2" {
			continue // the placement rule below is specific to the rename number
		}
		if base := filepath.Base(pos.Filename); base != "sys_linux.go" && !strings.HasPrefix(base, "sysnum_") {
			violations = append(violations, fmt.Sprintf(
				"sysRenameat2 is declared in %s; only sys_linux.go and sysnum_*.go may define it", base))
		}
	}
	uses := map[string][]int{}
	for id, obj := range info.Uses {
		if obj == nil || obj.Name() != "sysRenameat2" {
			continue
		}
		pos := fset.Position(id.Pos())
		uses[pos.Filename] = append(uses[pos.Filename], pos.Line)
	}
	for file, lines := range uses {
		base := filepath.Base(file)
		if base == "sys_linux.go" || strings.HasPrefix(base, "sysnum_") {
			continue
		}
		violations = append(violations, fmt.Sprintf(
			"sysRenameat2 is used in %s at lines %v; only sys_linux.go and sysnum_*.go may know it",
			base, lines))
	}

	// An open flag written as a number is unreadable: "0o1002" is O_WRONLY|O_CREAT
	// and "0o1000" is O_TRUNC, which is exactly what the text patterns look for by
	// name. The flags argument of an open call must be made of named constants.
	// Deterministic order: the walk visits files in the order they were parsed, and
	// the occurrence numbers have to mean the same thing on every run.
	openFlagCount := map[string]int{}
	var openFlagKeys []string
	ast.Inspect(fileSetForRules(astFiles), func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		idx, ok := openFlagsPosition(info, call)
		if !ok {
			return true
		}
		if idx >= len(call.Args) {
			// Not "nothing to check": the table claims this call has flags at that
			// position, and either the table or the call is wrong. Staying silent here
			// is what would hide a mistake of exactly the R6-1 kind, so it is reported
			// as the rule's own failure (R6-5).
			violations = append(violations, fmt.Sprintf(
				"%s: the flags rule expects argument %d of %s, the call has %d; the position table "+
					"in openFlagsPosition is wrong (AC-24)",
				fset.Position(call.Pos()), idx, calleeName(info, call), len(call.Args)))
			return true
		}
		msgs, keys := openFlagsViolations(info, fset, call, idx, openFlagCount)
		openFlagKeys = append(openFlagKeys, keys...)
		violations = append(violations, msgs...)
		return true
	})

	// The open allow-list is held to the same standard as the deletion one: an entry
	// that matches no destructive open is stale, and a stale exemption is worse than
	// none because the next stage inherits it as if it were live (R5-2, R5-3).
	violations = append(violations, allowListIsExact(openFlagKeys, openFlagsAllowed)...)

	// A linkname or cgo pragma rebinds a name to a symbol the source never names, so
	// no static rule can tell what the program calls. They are banned outright.
	for _, pragma := range forbiddenPragmas(dir) {
		violations = append(violations, pragma)
	}

	// One package, one build: a subdirectory with its own package would not be
	// type-checked here at all, and its destructive calls would be invisible to the
	// rules below (the textual guard still sees them).
	for _, other := range otherPackages(dir, "main") {
		violations = append(violations, other)
	}

	for _, use := range rawSyscallUseSites(fset, info, astFiles) {
		if use.file == "sys_linux.go" {
			violations = append(violations, fmt.Sprintf(
				"%s: syscall.%s is used as a value even inside sys_linux.go; the raw entry points "+
					"may only appear as the function of a direct call there (AC-24)", use.pos, use.name))
			continue
		}
		violations = append(violations, fmt.Sprintf(
			"%s: syscall.%s is named outside sys_linux.go; the raw entry points must be called "+
				"directly there and never aliased, stored or passed to reflect (AC-24)",
			use.pos, use.name))
	}

	// The same argument for the standard-library opens the flags rules know about:
	// held as a value, the call they make is invisible to the rule that reads the flag
	// word, so the alias itself is the violation (R7-2).
	// An open that is also destructive is in both lists, so the same position could be
	// reported twice with the same wording. One message per site is what a reviewer
	// reads; a duplicate makes it look like two problems (R9-5).
	seenUse := map[string]bool{}
	for _, use := range append(openFuncUseSites(fset, info, astFiles),
		destructiveUseSites(fset, info, astFiles)...) {
		if seenUse[use.pos+"|"+use.name] {
			continue
		}
		seenUse[use.pos+"|"+use.name] = true
		violations = append(violations, fmt.Sprintf(
			"%s: %s is named but not called directly; a destructive call reached through a value hides "+
				"its arguments from the rules that check them, so call it by name (AC-24, R7-2, R8-1)%s",
			use.pos, use.name, use.heldByHint()))
	}

	// No numeric syscall numbers: otherwise a rename could be issued without ever
	// naming sysRenameat2.
	for _, c := range rawCalls {
		if lit, ok := c.nr.(*ast.BasicLit); ok {
			violations = append(violations, fmt.Sprintf(
				"%s: raw syscall call with the numeric literal %s; use a named constant so the "+
					"guards can see which syscall it is", c.pos, lit.Value))
			continue
		}
		// The syscall number has to be one the reviewer has seen by name. A local
		// copy or an expression would make the call invisible to this rule, and a
		// rename number would reach a destructive primitive through the back door.
		name := syscallNumberName(c.nr)
		switch {
		case strings.Contains(name, "RENAME") && name != "sysRenameat2":
			// rename and renameat overwrite their destination, which is the data loss
			// FR-30 exists to prevent. renameat2 with RENAME_NOREPLACE is the only
			// rename the program may issue.
			violations = append(violations, fmt.Sprintf(
				"%s: raw syscall call uses %s, a rename that can overwrite an existing "+
					"destination (FR-30)", c.pos, name))
		case !allowedSyscallNumbers[name]:
			violations = append(violations, fmt.Sprintf(
				"%s: raw syscall call uses %q; add it to allowedSyscallNumbers in this test only "+
					"when the primitive is reviewed (FR-30, AC-24)", c.pos, name))
		default:
			// One number can perform several operations, and the word that picks the
			// operation is read here rather than assumed: ioctl is TCGETS (a read of the
			// terminal's own settings) or TCSETS (a write), and only the first is what
			// isTerminal means. The position comes from the audit, exactly as the
			// renameat2 flag position does, so an audit and a rule cannot disagree in
			// silence (R11-1).
			if name == ioctlRequestNumber {
				layout, ok := rawSyscallLayouts[name]
				switch {
				case !ok || layout.requestArg < 0:
					violations = append(violations, fmt.Sprintf(
						"%s: %s is issued but rawSyscallLayouts gives it no request word to read", c.pos, name))
				case len(c.args) <= layout.requestArg:
					violations = append(violations, fmt.Sprintf(
						"%s: the %s call has %d arguments, too few to carry the request word at %d",
						c.pos, name, len(c.args), layout.requestArg))
				default:
					violations = append(violations,
						checkRequestWord(info, typePkg, c.args[layout.requestArg], layout.request, c.pos)...)
				}
			}
		}
	}
	return violations
}
