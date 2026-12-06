package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The "held as a value" half of the guard. A rule that reads the arguments of a call
// is blind to a call made through a value: the spelling at the call site says nothing,
// and the textual half, which matches patterns ending in "(", does not even see the
// name. So naming one of these functions without calling it is itself the violation,
// and it is checked on the type-checked package where an alias is unambiguous
// (R2-1, R3-1, R4-3, R7-2, R8-1). It lives in its own file to keep both files inside
// the NFR-9 size limit.

// heldByHint names the variable a value is held in when the guard can tell, so the
// message points at the alias and not only at the function it hides.
func (u rawUse) heldByHint() string {
	if u.holder == "" {
		return ""
	}
	return "; held by " + u.holder
}

type rawUse struct {
	file, pos, name string
	// holder is the variable, field or parameter the value is kept in, when the guard
	// can name it. Without it a message says "os.OpenFile is named but not called"
	// somewhere in a large file, and the reader has to hunt for the alias (R9-5).
	holder string
}

// rawSyscallUseSites lists every place the raw entry points of the syscall package
// are named *as a value*: assigned, returned, stored, passed to reflect. Naming one
// where it can become a value is what makes a call invisible to the shape rules, so
// the only appearance allowed anywhere is the callee of a direct call, and only in
// the primitive file. In particular "reflect.ValueOf(syscall.Syscall6)" inside
// sys_linux.go is a violation, not an exemption (R4-3): the primitive file is where
// the entry points are legal to call, not where they are legal to hold.
func rawSyscallUseSites(fset *token.FileSet, info *types.Info, files []*ast.File) []rawUse {
	return valueUseSites(fset, info, files, func(pkgPath, pkgName, objName string) bool {
		return pkgPath == "syscall" && rawSyscallFuncNames[objName]
	})
}

// openFuncUseSites reports the open-style functions of the position table that are
// named without being called. The flags rule reads the flags of a *call* to a known
// function, so an alias hides a call as completely as an alias hid a raw syscall
// (R2-1): `open := syscall.Open; open(p, mode, 0)` reached an O_WRONLY open that no
// rule reported and no allow-list entry could name (R7-2).
func openFuncUseSites(fset *token.FileSet, info *types.Info, files []*ast.File) []rawUse {
	return valueUseSites(fset, info, files, func(pkgPath, pkgName, objName string) bool {
		_, listed := openFlagsPositions[pkgName+"."+objName]
		return listed
	})
}

// destructiveFuncNames lists the functions and methods that destroy or overwrite, by
// "package.Name". A value held to one of them defeats the textual half of the guard,
// which recognises a call by the spelling at the call site: `rm := r.Remove; rm(name)`
// contains no pattern at all, and five of the patterns end in "(" so they cannot match
// a name that is never called (R8-1).
var destructiveFuncNames = map[string]bool{
	"os|Remove":      true, // also matches the method os.Root.Remove
	"os|RemoveAll":   true,
	"os|Create":      true,
	"os|OpenFile":    true,
	"os|WriteFile":   true,
	"os|Rename":      true,
	"os|Truncate":    true,
	"syscall|Unlink": true,
	// syscall|Unlinkat is deliberately absent: the syscall package does not declare it
	// (unlinkat lives in x/sys/unix), and listing a name nothing can declare makes the
	// rule look stricter than it is.
	"syscall|Creat":     true,
	"syscall|Rename":    true,
	"syscall|Renameat":  true,
	"syscall|Ftruncate": true,
	"syscall|Rmdir":     true,
	"syscall|Open":      true,
	"syscall|Openat":    true,
}

// destructiveUseSites reports destructive functions that are named without being
// called directly. Naming one is what makes the resulting call invisible to the rules
// that read a call's arguments, so the alias is the violation, wherever it is stored:
// a variable, a struct field, a closure or a parameter.
func destructiveUseSites(fset *token.FileSet, info *types.Info, files []*ast.File) []rawUse {
	return valueUseSites(fset, info, files, func(pkgPath, pkgName, objName string) bool {
		return destructiveFuncNames[pkgName+"|"+objName]
	})
}

// valueUseSites reports every object the predicate recognises that is named without
// being the function of a direct call. Holding such a value is what makes a call
// invisible to the shape rules, so the use itself is the violation.
func valueUseSites(fset *token.FileSet, info *types.Info, files []*ast.File,
	recognises func(pkgPath, pkgName, objName string) bool) []rawUse {
	directCallees := map[ast.Node]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				directCallees[sel.Sel] = true
			}
			return true
		})
	}
	var out []rawUse
	for id, obj := range info.Uses {
		if obj == nil {
			continue
		}
		pkg := obj.Pkg()
		if pkg == nil || !recognises(pkg.Path(), pkg.Name(), obj.Name()) {
			continue
		}
		if directCallees[id] {
			continue
		}
		pos := fset.Position(id.Pos())
		out = append(out, rawUse{
			file: filepath.Base(pos.Filename), pos: pos.String(), name: obj.Name(),
			holder: holderOf(id, files),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pos < out[j].pos })
	return out
}

// TestDestructiveNameListMatchesTheTextualPatterns keeps the two halves of the guard
// describing the same set of functions. The textual half matches spellings; this half
// matches objects, and a name that only one of them knows is a hole in one direction
// and a false positive in the other (R8-1).
func TestDestructiveNameListMatchesTheTextualPatterns(t *testing.T) {
	// Every function named here must also be reachable as a pattern, because the
	// direct call form is checked by the textual half.
	// The opens are the exception, and a legitimate one: they are covered by the rule
	// that reads the flag word, not by a name pattern, because opening is only
	// destructive for some modes.
	coveredByFlags := map[string]bool{}
	for qualified := range openFlagsPositions {
		// "os.OpenFile" in the position table, "os|OpenFile" here: same function.
		coveredByFlags[strings.Replace(qualified, ".", "|", 1)] = true
	}
	for qualified := range destructiveFuncNames {
		if coveredByFlags[qualified] {
			continue
		}
		// "os|Remove" -> "Remove"; a pattern is spelled "os.Remove", ".Remove(" or
		// "RemoveAll", so the bare member name is what the two halves can agree on.
		fn := qualified[strings.IndexByte(qualified, '|')+1:]
		found := false
		for _, pat := range deletionPatterns {
			p := pat
			if i := strings.IndexByte(p, '.'); i >= 0 {
				p = p[i+1:] // ".Remove(" also covers a method form
			}
			if p == fn || strings.TrimSuffix(p, "(") == fn {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s is guarded as a value but no deletion pattern names %q: "+
				"the direct call would be invisible to the textual half", qualified, fn)
		}
	}
}

// TestValueUseRulesAreNotVacuous proves the alias rule reports the forms it claims to:
// a package-level variable, a local, a struct field and a method value.
func TestValueUseRulesAreNotVacuous(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"package variable", "var sneaky = os.Remove\n"},
		{"local variable", "func f(p string) error { sneaky := os.Remove; return sneaky(p) }\n"},
		{"struct field", "type holder struct{ fn func(string) error }\n\n" +
			"var fieldHolder = holder{fn: os.Remove}\n"},
		{"method value", "func m(r *os.Root, n string) error { fn := r.Remove; return fn(n) }\n"},
		{"closure", "func c() func(string) error { return os.Remove }\n"},
	} {
		// One subtest per form of holding a destructive function, in parallel: each
		// case costs two type-checks of the program copy, so the wall time of this test
		// was five times the cost of one case. The cases share only the locked importer
		// (see guardImporter) and a directory of their own.
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			valueUseCase(t, tc.name, tc.body)
		})
	}
}

// valueUseCase is one case of TestValueUseRulesAreNotVacuous, out of the loop so the
// cases can run side by side. It answers the case's question with the case's own
// name; nothing about what is asserted changed.
func valueUseCase(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	for _, file := range mustProgramFiles(t) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(file)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture without the case's body is the control: the case only proves
	// something if it adds a violation the control does not already produce. A
	// shared "var _ = syscall.Rename" in every fixture made this test report the
	// alias rule as working even with the rule deleted (R9-2).
	// The control keeps both imports live without naming anything destructive:
	// an unused import would fail the type check before the rule is ever asked.
	base := "package main\n\nimport (\n\t\"os\"\n\t\"syscall\"\n)\n\n" +
		"var _ = os.Getpid\nvar _ = syscall.Getuid\n\n"
	control := filepath.Join(dir, "alias.go")
	if err := os.WriteFile(control, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	baseViolations := aliasViolations(t, dir)

	if err := os.WriteFile(control, []byte(base+body), 0o600); err != nil {
		t.Fatal(err)
	}
	v := aliasViolations(t, dir)
	if bad := violationsWithPrefix(v, "type check:"); len(bad) > 0 {
		t.Errorf("%s: the fixture does not type-check:\n  %s", name, strings.Join(bad, "\n  "))
		return
	}
	if bad := violationsWithPrefix(baseViolations, "type check:"); len(bad) > 0 {
		t.Errorf("%s: the control fixture does not type-check:\n  %s", name, strings.Join(bad, "\n  "))
		return
	}
	added := newViolations(baseViolations, v)
	if len(added) == 0 {
		t.Errorf("%s: holding a destructive function this way produced no violation that the "+
			"control did not already produce (%d violations before and after)", name, len(v))
		return
	}
	mentioned := false
	for _, x := range added {
		if strings.Contains(x, "is named but not called directly") {
			mentioned = true
		}
	}
	if !mentioned {
		t.Errorf("%s: the new violations came from another rule, not the alias rule: %v", name, added)
	}
}

// mustProgramFiles lists the non-test sources of the program.
func mustProgramFiles(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range names {
		if !isTestFile(n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		t.Fatal("no program sources found, the check would pass vacuously")
	}
	return out
}

// aliasViolations runs both halves of the guard over the scratch copy.
func aliasViolations(t *testing.T, dir string) []string {
	t.Helper()
	v := syscallDisciplineViolations(t, dir)
	hits, err := scanForDeletions(dir)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for _, h := range notAllowed(deletionKeys(hits), deletionAllowed) {
		v = append(v, "textual: "+h)
	}
	return v
}

// newViolations returns the messages present in after but not in before.
func newViolations(before, after []string) []string {
	seen := map[string]bool{}
	for _, v := range before {
		seen[withoutPositions(v)] = true
	}
	var out []string
	for _, v := range after {
		if !seen[withoutPositions(v)] {
			out = append(out, v)
		}
	}
	return out
}

// withoutPositions strips the file:line:col prefix so a violation that only moved
// because the fixture grew is not counted as new.
func withoutPositions(v string) string {
	if i := strings.Index(v, ": "); i > 0 && strings.Contains(v[:i], ".go:") {
		return v[i+2:]
	}
	return v
}

// TestAliasRuleReportsEachSiteOnce is the R9-5 regression: opens sit in both name
// lists, and their results were concatenated, so one alias produced two identical
// messages.
func TestAliasRuleReportsEachSiteOnce(t *testing.T) {
	dir := t.TempDir()
	for _, name := range mustProgramFiles(t) {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(name)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := "package main\n\nimport \"os\"\n\nvar dupAlias = os.OpenFile\n"
	if err := os.WriteFile(filepath.Join(dir, "dup.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, v := range syscallDisciplineViolations(t, dir) {
		if strings.Contains(v, "is named but not called directly") && strings.Contains(v, "dup.go:5") {
			count++
		}
	}
	if count != 1 {
		t.Errorf("one aliased open produced %d alias violations, want 1", count)
	}
}

// holderOf walks up from a named value to the declaration or assignment that stores it.
// It answers a question a reviewer asks first: which name is hiding this call?
func holderOf(id *ast.Ident, files []*ast.File) string {
	var holder string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil || holder != "" {
				return n == nil
			}
			switch x := n.(type) {
			case *ast.ValueSpec:
				for _, name := range x.Names {
					if name != id {
						continue
					}
					holder = "const/var " + name.Name
					return false
				}
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if name, ok := lhs.(*ast.Ident); ok && name == id {
						holder = "variable " + name.Name
						return false
					}
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel == id {
						holder = "field " + sel.Sel.Name
						return false
					}
				}
				for _, rhs := range x.Rhs {
					if rhs == id {
						// Named on the right-hand side of an assignment to some other name.
						for _, lhs := range x.Lhs {
							if name, ok := lhs.(*ast.Ident); ok {
								holder = "variable " + name.Name
								return false
							}
						}
					}
				}
			case *ast.KeyValueExpr:
				if x.Value == id {
					if key, ok := x.Key.(*ast.Ident); ok {
						holder = "field " + key.Name
						return false
					}
				}
			case *ast.ReturnStmt:
				for _, r := range x.Results {
					if r == id {
						holder = "a return value"
						return false
					}
				}
			case *ast.CallExpr:
				for _, a := range x.Args {
					if a == id {
						holder = "a function argument"
						return false
					}
				}
			}
			return true
		})
		if holder != "" {
			break
		}
	}
	return holder
}
