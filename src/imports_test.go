package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// AC-24 says what the program may not do, and both halves of the guard implement that
// by recognising names. Every rule of that shape — the deletion patterns, the value
// rules, the open-flags table — knows only the packages it was written against, so a
// destructive call from a third-party package is invisible to all of them at once.
// golang.org/x/sys/unix is the exact example: it declares Unlink, Rmdir, Creat,
// Renameat and Open, our own comment even says unlinkat "lives in x/sys/unix", and
// `return unix.Unlink(p)` passed the guard untouched (R9-3).
//
// Rather than chase every wrapper package, the program is required to import nothing
// but the standard library. That is also what NFR-1 asks for in practice: one static
// binary, no supply chain to audit when the reviewer's only question is "does this
// program ever delete".

// stdlibOnlyViolations checks the imports of every program file under dir.
func stdlibOnlyViolations(t *testing.T, dir string) []string {
	t.Helper()
	var problems []string
	fset := token.NewFileSet()
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			case "testdata", "work", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || isTestFile(path) {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: parse: %v (guarding it as program code)", path, err))
			return nil
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		for _, imp := range f.Imports {
			p, err := strconvUnquote(imp.Path.Value)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: unreadable import %s", rel, imp.Path.Value))
				continue
			}
			if isStdlibPath(p) {
				continue
			}
			problems = append(problems, fmt.Sprintf(
				"%s: imports %q, which is not the standard library; the destructive-call rules only "+
					"know stdlib names, so anything else is a route around AC-24 (R9-3)", rel, p))
		}
		return nil
	})
	if err != nil {
		problems = append(problems, fmt.Sprintf("walk %s: %v", dir, err))
	}
	sort.Strings(problems)
	return problems
}

// isStdlibPath reports whether an import path belongs to the standard library. The
// rule is the one the go tool itself uses to separate std from module paths: a module
// path always has a dot in its first element.
func isStdlibPath(p string) bool {
	if p == "" || buildIsLocalImport(p) {
		return false
	}
	first := p
	if i := strings.IndexByte(p, '/'); i >= 0 {
		first = p[:i]
	}
	return !strings.Contains(first, ".")
}

func buildIsLocalImport(p string) bool { return strings.HasPrefix(p, ".") }

func strconvUnquote(s string) (string, error) {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '`') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1], nil
	}
	return "", fmt.Errorf("not a quoted string: %s", s)
}

func TestProgramImportsOnlyTheStandardLibrary(t *testing.T) {
	for _, v := range stdlibOnlyViolations(t, ".") {
		t.Error(v)
	}
}

func TestGoModRequiresNothing(t *testing.T) {
	// The module file is the other half of the same claim: an import cannot be added
	// without a require, and a require without an import means the check below is
	// looking at a dependency it did not ask for.
	raw, err := os.ReadFile(filepath.Join("..", "go.mod"))
	if err != nil {
		t.Fatalf("go.mod: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "require ") || line == "require (" {
			t.Errorf("go.mod has a dependency (%q); the program must build from the standard "+
				"library alone (AC-24, R9-3, NFR-1)", line)
		}
	}
	// And the module must not be vendored or replaced behind the check's back.
	for _, keyword := range []string{"replace ", "exclude "} {
		if strings.Contains(string(raw), keyword) {
			t.Errorf("go.mod contains %q, which the guard cannot audit (R9-3)", keyword)
		}
	}
}

// TestNonStdlibDestructiveCallIsRefused proves the rule bites on the case that motivated
// it: the shape of code that passed the whole guard before.
func TestNonStdlibDestructiveCallIsRefused(t *testing.T) {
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
	const body = "package main\n\n" +
		"import \"golang.org/x/sys/unix\"\n\n" +
		"func sneakyUnlink(p string) error { return unix.Unlink(p) }\n" +
		"func sneakyRmdir(p string) error { return unix.Rmdir(p) }\n"
	if err := os.WriteFile(filepath.Join(dir, "extra.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	v := stdlibOnlyViolations(t, dir)
	if len(v) == 0 {
		t.Fatal("a third-party import producing unlink was accepted")
	}
	matched := false
	for _, x := range v {
		if strings.Contains(x, "not the standard library") {
			matched = true
		}
	}
	if !matched {
		t.Errorf("reported %v, want the stdlib-only rule", v)
	}
}
