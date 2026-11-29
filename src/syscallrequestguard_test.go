package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"testing"
)

// This file holds the rule that reads the operation selector of a raw syscall, split
// out of syscalldisciplinerules_test.go by NFR-9. The selector is what makes one syscall
// number mean several operations, so it gets the same treatment as the no-replace flag:
// resolved through the type information, never matched as text.

// tcgetsValue is TCGETS from asm-generic/ioctl.h: 0x5401 on amd64, arm64 and riscv64
// alike. It lives here rather than in the production constant on purpose — the rule is
// the thing that must not agree with a moved constant by accident.
const tcgetsValue = 0x5401

// requestIdent looks through a conversion between integer types — the request has to
// reach a raw syscall as a uintptr, so the conversion is part of the call rather than a
// choice about what to do. It does not look through anything else: an addition, a call,
// a variable, all of those stop being the reviewed constant.
func requestIdent(info *types.Info, e ast.Expr) (*ast.Ident, bool) {
	for {
		conv, ok := e.(*ast.CallExpr)
		if !ok || len(conv.Args) != 1 || conv.Fun == nil || !info.Types[conv.Fun].IsType() {
			break
		}
		t := info.Types[conv.Fun].Type
		if t == nil || !isIntegerTypeName(t) {
			break
		}
		e = conv.Args[0]
	}
	id, ok := e.(*ast.Ident)
	return id, ok
}

// isIntegerTypeName keeps that unwrapping to the plain integer types a raw syscall
// argument is written with. Without it, a conversion to any type whose underlying type
// is integer — including a defined type with methods — would be read as the constant
// itself.
func isIntegerTypeName(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}

// checkRequestWord asserts that the request argument of an ioctl denotes the
// package-level constant the audit names and that its value is TCGETS. A syscall number
// is only half a decision: ioctl(…, TCGETS, …) reads the terminal's settings and
// ioctl(…, TCSETS, …) overwrites them, and both are SYS_IOCTL. Resolving the identifier
// is what makes a shadowed or reassigned request impossible, exactly as it does for the
// no-replace flag.
func checkRequestWord(info *types.Info, typePkg *types.Package, req ast.Expr, want string, pos token.Position) []string {
	if req == nil {
		return []string{fmt.Sprintf("the ioctl call at %s has no request argument to read", pos)}
	}
	id, ok := requestIdent(info, req)
	if !ok {
		return []string{fmt.Sprintf("the ioctl request at %s is %s, want the identifier %s: a computed "+
			"or literal request is a different operation than the one reviewed", pos, exprString(req), want)}
	}
	obj := info.Uses[id]
	if obj == nil {
		return []string{fmt.Sprintf("the ioctl request %q at %s does not resolve", id.Name, pos)}
	}
	if obj.Name() != want {
		return []string{fmt.Sprintf("the ioctl request at %s denotes %q, want %s", pos, obj.Name(), want)}
	}
	if obj.Parent() != typePkg.Scope() {
		return []string{fmt.Sprintf("%s at %s is not the package-level constant", want, pos)}
	}
	c, ok := obj.(*types.Const)
	if !ok {
		return []string{fmt.Sprintf("%s at %s is %s, want a constant", want, pos, obj.Type())}
	}
	if v, ok := constant.Int64Val(c.Val()); !ok || v != tcgetsValue {
		return []string{fmt.Sprintf("%s = %s, want %#x (TCGETS, asm-generic/ioctl.h): any other request is a "+
			"different ioctl, and the ones that write terminal attributes are not this program's business",
			want, c.Val(), tcgetsValue)}
	}
	return nil
}

// TestRequestWordAuditAgreesWithTheProgram pins the three facts the rule above reads,
// next to the mutations in syscallrequestguardbypass_test.go. The rule runs over a call
// site, so without this test a change to the production constant or to the audited
// position would be visible only while that call happens to exist.
func TestRequestWordAuditAgreesWithTheProgram(t *testing.T) {
	if tcgetsValue != 0x5401 {
		t.Errorf("tcgetsValue = %#x, want 0x5401 (TCGETS, asm-generic/ioctl.h)", tcgetsValue)
	}
	if tcgetsRequest != 0x5401 {
		t.Errorf("tcgetsRequest = %#x, want %#x: the program and the rule would then ask for different "+
			"ioctls, and only one of them is a read", tcgetsRequest, tcgetsValue)
	}
	layout, ok := rawSyscallLayouts[ioctlRequestNumber]
	if !ok {
		t.Fatalf("%s has no layout, so the request word is unaudited (R8-2)", ioctlRequestNumber)
	}
	if layout.requestArg != 2 {
		t.Errorf("%s: the request word is audited at argument %d, want 2: the call is "+
			"Syscall(SYS_IOCTL, fd, request, arg), and argument 0 is the number",
			ioctlRequestNumber, layout.requestArg)
	}
	if layout.request != "tcgetsRequest" {
		t.Errorf("%s: the audit names %q as the request, want tcgetsRequest", ioctlRequestNumber, layout.request)
	}
	if layout.requestWhy == "" {
		t.Errorf("%s: the audit does not say why this request is safe", ioctlRequestNumber)
	}
}
