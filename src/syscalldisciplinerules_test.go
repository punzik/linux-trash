package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Helpers of the syscall discipline rules. They live apart from the rule itself so
// that neither file grows past the size limit of NFR-9.

// syscallNumberName renders the syscall number argument as a comparable name: the
// package-qualified constant it denotes, or the local constant's name.
func syscallNumberName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return selectorName(x)
	}
	return ""
}

// selectorName renders a qualified identifier as "pkg.Name" for the rules above.
func selectorName(e ast.Expr) string {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
}

// guardImporter is one shared source importer: parsing the standard library
// sources afresh for every check made this guard cost seconds instead of
// milliseconds, and five checks share nothing but the parsed dependencies.
//
// Shared, and locked, so that a guard scenario can run on its own goroutine. The
// source importer keeps a map of the packages it has already built and gives that
// map no lock of its own, so the lock lives here: the work inside a cached lookup is
// a map read, which costs microseconds, while the one long build of each standard
// package happens once, with the lock held, and every other scenario waits for it.
// Recursion does not deadlock: an importer building a package type-checks it with its
// own internal importer over the same package map, so it never calls back into this
// wrapper. What is shared afterwards is the set of built packages, and go/types only
// reads an imported package it did not build itself (resolver.go tests
// imp.complete), so the concurrent checks agree on one immutable answer. The gate's
// race step is what re-checks that claim on every run.
var guardImporter = sync.OnceValue(func() types.Importer {
	return &lockedImporter{inner: importer.ForCompiler(token.NewFileSet(), "source", nil)}
})

// lockedImporter is the mutex around a types.Importer. Both halves of the interface
// are wrapped, because go/types calls ImportFrom when an importer answers it, and a
// wrapper that locks only Import would let the cache be written unlocked.
type lockedImporter struct {
	mu    sync.Mutex
	inner types.Importer
}

func (l *lockedImporter) Import(path string) (*types.Package, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner.Import(path)
}

func (l *lockedImporter) ImportFrom(path, srcDir string, mode types.ImportMode) (*types.Package, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// go/types asks for ImportFrom only when the importer answers it, and the source
	// importer does; the fallback keeps the wrapper honest if that ever changes.
	if from, ok := l.inner.(types.ImporterFrom); ok {
		return from.ImportFrom(path, srcDir, mode)
	}
	return l.inner.Import(path)
}

// isZeroLiteral reports whether an expression is the literal 0 and nothing else: the
// flag word the compaction swap of FR-45 passes (D3-35). It is deliberately a syntax
// check and not a value check: "0", "00" and "0x0" are the same number, and the rule
// is about what a reader of the call site sees — a flag word that is the number zero,
// written as the number zero, with no identifier for a rename rule to misread.
func isZeroLiteral(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == "0"
}

// checkNoreplaceFlag asserts that the flags argument of the single renameat2 call
// denotes the package-level constant renameNoreplace and that its value is
// RENAME_NOREPLACE, which is 1 in linux/fs.h. Resolving the identifier instead of
// matching its spelling is what makes a shadowed or reassigned flag impossible.
func checkNoreplaceFlag(info *types.Info, typePkg *types.Package, flags ast.Expr, pos token.Position) []string {
	if flags == nil {
		return []string{fmt.Sprintf("the renameat2 call at %s has too few arguments to carry a flag", pos)}
	}
	id, ok := flags.(*ast.Ident)
	if !ok {
		return []string{fmt.Sprintf("the renameat2 flags argument at %s is %s, want the identifier renameNoreplace",
			pos, exprString(flags))}
	}
	obj := info.Uses[id]
	if obj == nil {
		return []string{fmt.Sprintf("the renameat2 flags identifier %q at %s does not resolve", id.Name, pos)}
	}
	if obj.Name() != "renameNoreplace" {
		return []string{fmt.Sprintf("the renameat2 flags argument at %s denotes %q, want renameNoreplace",
			pos, obj.Name())}
	}
	if obj.Parent() != typePkg.Scope() {
		return []string{fmt.Sprintf("renameNoreplace at %s is not the package-level constant", pos)}
	}
	c, ok := obj.(*types.Const)
	if !ok {
		return []string{fmt.Sprintf("renameNoreplace at %s is %s, want a constant", pos, obj.Type())}
	}
	if v, ok := constant.Int64Val(c.Val()); !ok || v != 1 {
		return []string{fmt.Sprintf("renameNoreplace = %s, want 1 (RENAME_NOREPLACE from linux/fs.h)", c.Val())}
	}
	return nil
}

// rawSyscallSignatures are the syscall package entry points that take a syscall
// number at run time. A call is treated as raw when its callee has one of these
// signatures, whether it is written as syscall.Syscall6(...) or through a variable
// holding the function: matching the spelling of the callee would let
// "fn := syscall.Syscall6; fn(316, ...)" disappear from the check entirely.
// A raw syscall entry point of the syscall package is dangerous in a program whose
// one guarantee is "never overwrite": the syscall number is a run-time value, so
// any of these functions can issue rename, renameat, unlink or ftruncate. The rules
// below have to recognise a call to one of them however it is written. Matching the
// *spelling* of the callee, or even the printed type, is not enough: a named
// function type with the same underlying signature ("type rawSix func(a0, a1, ...
// uintptr) (uintptr, uintptr, syscall.Errno)") hides the call from both, and so does
// reflect.ValueOf(syscall.Syscall6).Call.
//
// So the check works on types, not text:
//
//   - the syscall package's own entry points are resolved to their objects, and any
//     use of one outside sys_linux.go is a violation (no aliases, no variables, no
//     reflect.ValueOf);
//   - a call is raw when the callee's type has the *underlying* shape of one of
//     those entry points, which named types and renamed parameters cannot change;
//   - the syscall number of a raw call must denote one of the reviewed constants,
//     and no *RENAME* number is allowed at all.
//
// rawShapeOf reports whether t has the underlying shape of a raw syscall entry
// point: n+0 uintptr parameters, and the results (uintptr, uintptr, Errno).
func rawShapeOf(t types.Type) (int, bool) {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Results().Len() != 3 || sig.Variadic() {
		return 0, false
	}
	if name := sig.Results().At(2).Type().String(); name != "syscall.Errno" {
		return 0, false
	}
	for i := 0; i < sig.Results().Len()-1; i++ {
		if name := sig.Results().At(i).Type().String(); name != "uintptr" {
			return 0, false
		}
	}
	n := sig.Params().Len()
	if n < 3 {
		return 0, false
	}
	for i := 0; i < n; i++ {
		if name := sig.Params().At(i).Type().String(); name != "uintptr" {
			return 0, false
		}
	}
	return n, true
}

// isRawSyscallCall reports whether the call goes to something shaped like a raw
// syscall entry point, wherever that value came from.
func isRawSyscallCall(info *types.Info, call *ast.CallExpr) bool {
	callee := call.Fun
	for {
		paren, ok := callee.(*ast.ParenExpr)
		if !ok {
			break
		}
		callee = paren.X
	}
	t := info.Types[callee].Type
	if t == nil {
		return false
	}
	_, ok := rawShapeOf(t)
	return ok
}

var rawSyscallFuncNames = map[string]bool{
	"Syscall": true, "Syscall6": true, "RawSyscall": true, "RawSyscall6": true, "Syscall9": true,
}

// denotes reports whether e is an identifier resolving to the object with this name.
func denotes(info *types.Info, e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	obj, ok := info.Uses[id]
	return ok && obj.Name() == name
}

// TestDeletionPatternsCoverDestructiveCalls pins the pattern set itself, so that
// removing a pattern cannot silently weaken the guard.
func TestDeletionPatternsCoverDestructiveCalls(t *testing.T) {
	mustMatch := []string{
		`os.Remove("x")`,
		`os.RemoveAll("x")`,
		`dir.Remove("x")`,
		`dir.RemoveAll("x")`,
		`syscall.Unlink("x")`,
		`syscall.Unlinkat(fd, "x", 0)`,
		`unlinkat(fd, "x", 0)`,
		`os.Rename("a", "b")`,
		`syscall.Rename("a", "b")`,
		`os.Create("x")`,
		`os.Truncate("x", 0)`,
		`os.OpenFile("x", os.O_WRONLY|os.O_TRUNC, 0o600)`,
		`os.WriteFile("x", b, 0o600)`,
		`syscall.Ftruncate(fd, 0)`,
		`syscall.Rmdir("x")`,
		`syscall.Syscall6(syscall.SYS_RENAMEAT2, ...)`,
		`syscall.Syscall(syscall.SYS_UNLINK, uintptr(unsafe.Pointer(p)), 0, 0)`,
		`syscall.Syscall(SYS_UNLINK, uintptr(unsafe.Pointer(p)), 0, 0)`,
		`f.Truncate(0)`,
	}
	for _, line := range mustMatch {
		matched := false
		for _, pat := range deletionPatterns {
			if strings.Contains(line, pat) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("no deletionPattern matches %q; the guard would miss it", line)
		}
	}
}

// isNumberOrSyscallConstant reports whether e is an integer literal or a reference
// to a syscall.SYS_* constant, optionally parenthesised: the only forms a hidden
// per-architecture number file may use.
func isNumberOrSyscallConstant(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return isNumberOrSyscallConstant(x.X)
	case *ast.BasicLit:
		return x.Kind == token.INT
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		return ok && pkg.Name == "syscall" && strings.HasPrefix(x.Sel.Name, "SYS_")
	}
	return false
}

// forbiddenPragmas reports //go:linkname and cgo binding pragmas, which connect a
// Go name to a symbol that no call site mentions (AC-24).
func forbiddenPragmas(dir string) []string {
	var out []string
	patterns := []string{"go:linkname", "go:cgo_import_dynamic", "go:cgo_unsafe_args"}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == "testdata" || info.Name() == "work" {
				return filepath.SkipDir
			}
			return nil
		}
		// Test files are skipped: this very file names the pragmas it forbids.
		if !strings.HasSuffix(path, ".go") || isTestFile(path) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			for _, pat := range patterns {
				// Only a real pragma counts: a directive at the start of the line,
				// written the way the go tool reads it, with no space after "//".
				if !strings.HasPrefix(trimmed, "//"+pat) {
					continue
				}
				out = append(out, fmt.Sprintf("%s:%d: %q is a link editor pragma; the program "+
					"must not bind a name to a symbol the guards cannot see (AC-24)",
					path, i+1, trimmed))
			}
		}
		return nil
	})
	if err != nil {
		return []string{fmt.Sprintf("walk %s: %v", dir, err)}
	}
	return out
}

// otherPackages reports .go files that are not package main next to the ones being
// checked. The program is a single package (NFR-9, D-24), and the type-based rules
// only see the package they type-check, so a second package is a hole rather than a
// detail (R3-3).
func otherPackages(dir, want string) []string {
	var out []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == "testdata" || info.Name() == "work" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || isTestFile(path) {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly)
		if err != nil {
			return err
		}
		if filepath.Dir(rel) != "." {
			// Any file in a subdirectory is a smuggling route, whatever its package
			// clause says: the type-checked rules read the top directory only, so a
			// nested `package main` file would be invisible to them while still
			// compiling, and a file named the same as one upstairs would even reuse its
			// allow-list key (R7-4). The program is one flat package.
			out = append(out, fmt.Sprintf(
				"%s: a .go file in a subdirectory; the program is one flat package, and a nested file "+
					"is not seen by the syscall discipline rules at all (AC-24)", rel))
			return nil
		}
		if f.Name.Name != want {
			out = append(out, fmt.Sprintf("%s: package %s, want %s: the program is one package, and "+
				"the syscall discipline rules only see that package (AC-24)", rel, f.Name.Name, want))
		}
		return nil
	})
	if err != nil {
		return []string{fmt.Sprintf("walk %s: %v", dir, err)}
	}
	return out
}

// openFlagsPosition returns the index of the flags argument of an open-style call,
// or false when the call is not one. The point is not the call itself but that its
// flags must be readable by name: O_WRONLY, O_CREAT and O_TRUNC are destructive
// access modes, and a numeric literal hides them from every text rule (R3-2).
// openFlagsPositions is the table of standard-library functions whose argument at the
// given index is a flag word. It is data, not a switch, so that it can be checked
// against the declarations themselves (flagsTableViolations) rather than trusted
// because whoever typed it remembered the signatures (R6-1).
//
// Functions that merely look like opens stay out: os.Open takes only a path,
// os.CreateTemp's second argument is a pattern and os.NewFile's is a name,
// syscall.Openat2 takes an open_how pointer, and syscall.Creat's second argument is
// the permission while its access mode is fixed by the function itself. Pointing at
// any of those evaluates a string or a permission as a mode and reports nonsense the
// only escape from which is an allow-list (R5-4, R6-1). Functions whose mode is fixed
// by definition are the textual rule's job, because the name alone says the file will
// be written.
var openFlagsPositions = map[string]int{
	"os.OpenFile":    1, // OpenFile(name string, flag int, perm FileMode)
	"syscall.Open":   1, // Open(path string, mode int, perm uint32)
	"syscall.Openat": 2, // Openat(dirfd int, path string, flags int, mode uint32)
}

func openFlagsPosition(info *types.Info, call *ast.CallExpr) (int, bool) {
	name := calleeName(info, call)
	if idx, listed := openFlagsPositions[name]; listed {
		return idx, true
	}
	switch name {
	case "syscall.Syscall", "syscall.Syscall6", "syscall.RawSyscall", "syscall.RawSyscall6":
		// The route the engine itself uses for directories. Without this branch the
		// flags of a raw openat were checked by nobody: the syscall number is in the
		// allow-list, only args[0] was screened for literals, and no text pattern
		// mentions SYS_OPENAT (R5-1).
		if len(call.Args) == 0 {
			return 0, false
		}
		nr, resolved := resolvedSyscallNumber(info, call.Args[0])
		if !resolved {
			return 0, false // the number rule reports it as an unresolvable argument
		}
		if layout, known := rawSyscallLayouts[nr]; known && layout.kind == "open" {
			return layout.flagsArg, true
		}
	}
	return 0, false
}

// resolvedSyscallNumber renders the syscall-number argument of a raw call as the name
// the *object* denotes, not the spelling at the call site. Spelling is what let
// `sysFstatAt := uintptr(87)` — unlink on x86-64 — pass as an allow-listed number: the
// rules matched a name, the program called a number (R9-1). An identifier therefore
// counts only when it resolves to a package-level constant, and a selector only when
// it resolves into the syscall package.
func resolvedSyscallNumber(info *types.Info, arg ast.Expr) (name string, ok bool) {
	switch x := arg.(type) {
	case *ast.SelectorExpr:
		obj := info.Uses[x.Sel]
		if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != "syscall" {
			return "", false
		}
		return obj.Pkg().Name() + "." + obj.Name(), true
	case *ast.Ident:
		obj := info.Uses[x]
		if obj == nil {
			return "", false
		}
		if _, isConst := obj.(*types.Const); !isConst {
			return "", false // a variable, a parameter, a parameter of a closure
		}
		if obj.Pkg() != nil && obj.Pkg().Path() == "syscall" {
			return obj.Pkg().Name() + "." + obj.Name(), true
		}
		if obj.Pkg() == nil || obj.Pkg().Name() != "main" {
			return "", false
		}
		return obj.Name(), true // the per-architecture sysnum_* constants
	}
	return "", false
}

// syscallArgNumber renders the syscall-number argument of a raw call as the name of
// the constant it denotes, so an allow-listed number can still be identified.
func syscallArgNumber(info *types.Info, arg ast.Expr) string {
	id, ok := arg.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	obj := info.Uses[id.Sel]
	if obj == nil || obj.Pkg() == nil {
		return id.Sel.Name
	}
	return obj.Pkg().Name() + "." + id.Sel.Name
}

// calleeName renders the callee of a call as "pkg.Func" when it denotes a function
// of an imported package, and as the bare name otherwise.
func calleeName(info *types.Info, call *ast.CallExpr) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		if id, ok := call.Fun.(*ast.Ident); ok {
			return id.Name
		}
		return ""
	}
	obj := info.Uses[sel.Sel]
	if obj == nil || obj.Pkg() == nil {
		return sel.Sel.Name
	}
	return obj.Pkg().Name() + "." + sel.Sel.Name
}

// fileSetForRules collects the parsed files so one ast.Inspect can walk all of them.
func fileSetForRules(files []*ast.File) *ast.File {
	combined := &ast.File{Name: ast.NewIdent("main")}
	for _, f := range files {
		combined.Imports = append(combined.Imports, f.Imports...)
		combined.Decls = append(combined.Decls, f.Decls...)
	}
	return combined
}
