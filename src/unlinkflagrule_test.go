package main

// The rule that reads the flag word of the raw unlinkat calls of --purge (FR-55, AC-24).
//
// It lives apart from rawsyscalllayout_test.go for one reason: that file holds the audit
// table, and NFR-9 counts lines per file. The table says where the flag word of a call is,
// this file says what it may be, and the two have to agree — an audit that names a position
// no rule reads is how R8-2 and R11-1 were both produced.

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
	"testing"
)

// checkUnlinkFlags asserts what the flag word of a raw unlinkat call may be: the literal 0,
// which unlinkat(2) documents as "remove a name", or the package-level constant atRemoveDir
// (AT_REMOVEDIR from linux/fs.h, "remove an empty directory"), and nothing else. Resolving the
// identifier instead of matching its spelling is what makes a shadowed or reassigned flag
// impossible, and the vocabulary is checked rather than assumed because one number means two
// different operations — the lesson R9-1 taught about the open and the rename flag words.
func checkUnlinkFlags(info *types.Info, typePkg *types.Package, flags ast.Expr, pos token.Position) []string {
	if flags == nil {
		return []string{fmt.Sprintf("the unlinkat call at %s has too few arguments to carry a flag", pos)}
	}
	switch f := flags.(type) {
	case *ast.BasicLit:
		if f.Kind != token.INT || f.Value != "0" {
			return []string{fmt.Sprintf("the unlinkat flags argument at %s is %s, want the literal 0 "+
				"or atRemoveDir", pos, f.Value)}
		}
		return nil
	case *ast.Ident:
		obj := info.Uses[f]
		if obj == nil {
			return []string{fmt.Sprintf("the unlinkat flags identifier %q at %s does not resolve",
				f.Name, pos)}
		}
		if obj.Name() != "atRemoveDir" {
			return []string{fmt.Sprintf("the unlinkat flags argument at %s denotes %q, want the literal "+
				"0 or atRemoveDir", pos, obj.Name())}
		}
		if obj.Parent() != typePkg.Scope() {
			return []string{fmt.Sprintf("atRemoveDir at %s is not the package-level constant; a local "+
				"declaration of that name changes what the call removes", pos)}
		}
		c, ok := obj.(*types.Const)
		if !ok {
			return []string{fmt.Sprintf("atRemoveDir at %s is %s, want a constant", pos, obj.Type())}
		}
		if v, ok := constant.Int64Val(c.Val()); !ok || v != 0x200 {
			return []string{fmt.Sprintf("atRemoveDir = %s, want 512 (AT_REMOVEDIR from linux/fs.h)",
				c.Val())}
		}
		return nil
	}
	return []string{fmt.Sprintf("the unlinkat flags argument at %s is %s, want the literal 0 or "+
		"atRemoveDir", pos, exprString(flags))}
}

// unlinkFlagViolations audits every raw unlinkat call of the parsed package. The number is
// allowed because --purge removes (FR-55), and what makes it allowed is the flag word: one
// primitive removes a name, one removes an empty directory, and a third flag would be a third
// operation nobody reviewed. The position comes from rawSyscallLayouts rather than from a
// constant here, for the reason R11-1 gives, and the file rule is the one D3-5 makes: the
// destructive primitive is one file a reviewer can read at once, so an unlinkat anywhere else
// is a violation even where the textual allow-list would not notice it.
func unlinkFlagViolations(info *types.Info, typePkg *types.Package, fset *token.FileSet,
	files []*ast.File) []string {

	layout, audited := rawSyscallLayouts["syscall.SYS_UNLINKAT"]
	if !audited || layout.kind != "unlink" || layout.flagsArg < 0 {
		return []string{"rawSyscallLayouts does not give syscall.SYS_UNLINKAT an unlink-style flag " +
			"word, so the flag rule has no position to read and the audit is not the source of truth " +
			"it claims to be (R11-1)"}
	}
	var problems []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isRawSyscallCall(info, call) || len(call.Args) == 0 {
				return true
			}
			// The number is read the way the other rules read it: resolved to the constant it
			// denotes, so a local variable of the same name is not mistaken for the number.
			nr, ok := resolvedSyscallNumber(info, call.Args[0])
			if !ok || nr != "syscall.SYS_UNLINKAT" {
				return true
			}
			pos := fset.Position(call.Lparen)
			if base := filepath.Base(pos.Filename); base != "sys_linux.go" {
				problems = append(problems, fmt.Sprintf(
					"%s: the unlinkat call is in %s, want sys_linux.go: the destructive primitive is "+
						"one file a reviewer can read at once (NFR-4, D3-5)", pos, base))
			}
			if layout.flagsArg >= len(call.Args) {
				problems = append(problems, fmt.Sprintf(
					"%s: the layout expects the flag word at argument %d and the call has %d "+
						"arguments; the table in rawSyscallLayouts is wrong (AC-24)",
					pos, layout.flagsArg, len(call.Args)))
				return true
			}
			problems = append(problems,
				checkUnlinkFlags(info, typePkg, call.Args[layout.flagsArg], pos)...)
			return true
		})
	}
	return problems
}

// TestUnlinkFlagRuleReadsTheFlagWord proves the half of the unlink audit that a text scan
// cannot see: the number is allow-listed, and what makes it allowed is the flag word. A rule
// that reports everything looks identical to one that reports the right things (R5-4), so the
// test hands the rule an honest primitive and deliberately broken ones, and requires silence
// about the first and a reason for each of the second.
func TestUnlinkFlagRuleReadsTheFlagWord(t *testing.T) {
	const header = "package main\n\nimport (\n\t\"syscall\"\n\t\"unsafe\"\n)\n\n"
	const named = "const atRemoveDir = 0x200\n\n"
	primitive := func(flag string) string {
		return header + named +
			"func remove(dirFD int, name string) error {\n" +
			"\tp, err := syscall.BytePtrFromString(name)\n" +
			"\tif err != nil {\n\t\treturn err\n\t}\n" +
			"\t_, _, errno := syscall.Syscall(syscall.SYS_UNLINKAT, uintptr(dirFD),\n" +
			"\t\tuintptr(unsafe.Pointer(p)), " + flag + ")\n" +
			"\treturn errno\n}\n"
	}
	for _, tc := range []struct {
		name string
		file string // the name the rule sees, so the file rule is exercised too
		body string
		want string // a fragment the message must contain; "" means the rule must stay silent
	}{
		{
			name: "the literal zero removes a name",
			file: "sys_linux.go",
			body: primitive("0"),
			want: "",
		},
		{
			name: "the named constant removes an empty directory",
			file: "sys_linux.go",
			body: primitive("atRemoveDir"),
			want: "",
		},
		{
			name: "a bare number is not a reviewed flag",
			file: "sys_linux.go",
			body: primitive("0x200"),
			want: "want the literal 0 or atRemoveDir",
		},
		{
			// The syscall package does not export AT_REMOVEDIR (the type check says
			// "undefined: syscall.AT_REMOVEDIR"), which is why sys_linux.go names the bit
			// itself the way it names RENAME_NOREPLACE. A call that invents another spelling
			// of it is still not the reviewed constant.
			name: "another spelling of the same bit",
			file: "sys_linux.go",
			body: header + "const removeDir = 0x200\n\n" +
				primitive("removeDir")[len(header)+len(named):],
			want: "denotes \"removeDir\"",
		},
		{
			name: "a constant of the wrong value",
			file: "sys_linux.go",
			body: header + "const atRemoveDir = 0\n\n" + primitive("atRemoveDir")[len(header)+len(named):],
			want: "want 512",
		},
		{
			name: "a local constant of the same name",
			file: "sys_linux.go",
			body: header + named +
				"func remove(dirFD int, name string) error {\n" +
				"\tconst atRemoveDir = 0\n" +
				"\tp, err := syscall.BytePtrFromString(name)\n" +
				"\tif err != nil {\n\t\treturn err\n\t}\n" +
				"\t_, _, errno := syscall.Syscall(syscall.SYS_UNLINKAT, uintptr(dirFD), " +
				"uintptr(unsafe.Pointer(p)), atRemoveDir)\n" +
				"\treturn errno\n}\n",
			want: "not the package-level constant",
		},
		{
			name: "an unlinkat outside the primitive file",
			file: "purgeops.go",
			body: primitive("0"),
			want: "want sys_linux.go",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, tc.file, tc.body, 0)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			info := &types.Info{
				Uses:  map[*ast.Ident]types.Object{},
				Defs:  map[*ast.Ident]types.Object{},
				Types: make(map[ast.Expr]types.TypeAndValue),
			}
			conf := types.Config{
				Importer: guardImporter(),
				Error:    func(err error) { t.Fatalf("type check: %v", err) },
			}
			pkg, err := conf.Check("main", fset, []*ast.File{f}, info)
			if err != nil {
				t.Fatalf("type check: %v", err)
			}
			got := unlinkFlagViolations(info, pkg, fset, []*ast.File{f})
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("reported %v, want silence", got)
				}
				return
			}
			if len(got) == 0 {
				t.Fatalf("reported nothing, want a violation containing %q", tc.want)
			}
			for _, x := range got {
				if strings.Contains(x, tc.want) {
					return
				}
			}
			t.Errorf("reported %v, want one containing %q", got, tc.want)
		})
	}
}
