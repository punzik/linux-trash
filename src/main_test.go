package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"
)

// runOnce drives the whole command line through run(), which is the body of
// main; nothing here needs a terminal or a filesystem.
func runOnce(t *testing.T, argv ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(argv, strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersionAndHelp(t *testing.T) {
	t.Run("version", func(t *testing.T) {
		code, out, errOut := runOnce(t, "--version")
		if code != exitOK {
			t.Errorf("exit = %d, want %d", code, exitOK)
		}
		if want := "trash (linux-trash) "; !strings.HasPrefix(out, want) {
			t.Errorf("stdout = %q, want it to start with %q", out, want)
		}
		if errOut != "" {
			t.Errorf("stderr = %q, want empty", errOut)
		}
	})
	t.Run("help", func(t *testing.T) {
		code, out, errOut := runOnce(t, "--help")
		if code != exitOK {
			t.Errorf("exit = %d, want %d", code, exitOK)
		}
		// What the help text says is help_test.go's business; this test owns the two
		// things FR-6 and AC-26 ask of the entry point: the channel and the code.
		if first, _, _ := strings.Cut(out, "\n"); first != "Usage: trash [OPTION]... [FILE]..." {
			t.Errorf("stdout starts with %q, want the usage line", first)
		}
		if errOut != "" {
			t.Errorf("stderr = %q, want empty", errOut)
		}
	})
}

// holdModeUnregistered removes a mode from the dispatch table for the duration of one
// test, and puts it back at the end. 3e registered the last mode of stage 3, so the
// dispatch refusal no longer has a real trigger — but it is the safety net the run()
// dispatch promises for the stages that add modes, and this keeps it honest from the
// entry point (the sibling of holdOptionPending in cli_test.go, same D3-46 reasoning).
func holdModeUnregistered(t *testing.T, m mode) {
	t.Helper()
	old, had := modes[m]
	delete(modes, m)
	t.Cleanup(func() {
		if had {
			modes[m] = old
		}
	})
}

// TestUnregisteredModesRefuse pins the safety property of the dispatch: every mode this
// build implements is registered, and a mode that is not registered is still reported as
// not implemented instead of doing something partial with the basket (FR-1, FR-30,
// NFR-4). Stage 3 registered all six modes, so the first half is now a complete list and
// the second half is tested on a held mode: the refusal branch in run() stays for the
// stages that add modes, and a mode that lands without being registered still cannot
// pass silently — the loop below would print the refusal for a mode that was supposed
// to work.
func TestUnregisteredModesRefuse(t *testing.T) {
	for m, owner := range map[mode]string{
		modeRemove: "1c2", modeList: "3a", modeRestore: "3b",
		modePurge: "3c", modeFSCK: "3d", modeInit: "3e",
	} {
		if _, ok := modes[m]; !ok {
			t.Fatalf("mode %s is not registered; substage %s owns it", m, owner)
		}
	}
	holdModeUnregistered(t, modeInit)
	for _, argv := range [][]string{
		{"--init", "/tmp"},
	} {
		code, out, errOut := runOnce(t, argv...)
		if code != exitFailure {
			t.Errorf("run(%v) exit = %d, want %d", argv, code, exitFailure)
		}
		if out != "" {
			t.Errorf("run(%v) stdout = %q, want empty: an unimplemented mode may report nothing as done", argv, out)
		}
		if !strings.Contains(errOut, "not implemented at this build stage") {
			t.Errorf("run(%v) stderr = %q, want the not-implemented notice", argv, errOut)
		}
	}
}

// TestNoOperandsCoversBothExitCodes is the FR-7/AC-5 pair: without -f the invocation is
// an error with the try-help line, with -f it succeeds in silence.
func TestNoOperandsCoversBothExitCodes(t *testing.T) {
	code, out, errOut := runOnce(t, "--")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	if errOut != "trash: missing operand\n"+tryHelp+"\n" {
		t.Errorf("stderr = %q, want the missing-operand pair", errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	code, out, errOut = runOnce(t, "-f")
	if code != exitOK {
		t.Errorf("trash -f exit = %d, want %d", code, exitOK)
	}
	if out != "" || errOut != "" {
		t.Errorf("trash -f output = %q/%q, want none", out, errOut)
	}
}

func TestUsageErrorsPrintTryHelp(t *testing.T) {
	code, out, errOut := runOnce(t, "--bogus")
	if code != exitFailure {
		t.Errorf("exit = %d, want %d", code, exitFailure)
	}
	for _, want := range []string{"trash: unrecognized option '--bogus'\n", tryHelp + "\n"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr = %q, want it to contain %q", errOut, want)
		}
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
}

// TestNotImplementedDoesNotPrintTryHelp: the not-implemented notice is not an argument
// error, so the try-help line would be misleading (FR-7).
func TestNotImplementedDoesNotPrintTryHelp(t *testing.T) {
	_, _, errOut := runOnce(t, "file")
	if strings.Contains(errOut, "Try 'trash --help'") {
		t.Errorf("stderr = %q, want no try-help line for a not-implemented notice", errOut)
	}
}

func TestMountinfoPathOverride(t *testing.T) {
	// §6: TRASH_MOUNTINFO redirects the table for tests, anything else is the
	// kernel table.
	t.Setenv("TRASH_MOUNTINFO", "")
	if got := mountinfoPath(); got != "/proc/self/mountinfo" {
		t.Errorf("mountinfoPath() with an empty override = %q", got)
	}
	t.Setenv("TRASH_MOUNTINFO", "/tmp/table")
	if got := mountinfoPath(); got != "/tmp/table" {
		t.Errorf("mountinfoPath() with an override = %q, want /tmp/table", got)
	}
}

func TestMainPassesTheThreeStreamsToRun(t *testing.T) {
	// main is the last place where the streams of a question are chosen, and no test can
	// reach it: every test enters through run and hands it its own buffers. A wrong
	// descriptor here — the answers read from nil, the question sent to the wrong
	// standard stream — is invisible to the whole suite while the installed binary asks
	// questions nobody can answer. That is the same class of gap the round-3 major was,
	// one level up, so the wiring is pinned where it is written.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	var body *ast.BlockStmt
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == "main" && fn.Recv == nil {
			body = fn.Body
			break
		}
	}
	if body == nil {
		t.Fatal("main not found in main.go")
	}
	if len(body.List) != 1 {
		t.Fatalf("main has %d statements, want the one os.Exit(run(...)) this check reads",
			len(body.List))
	}

	// The shape first: main stays the thin exit wrapper AC-12 asks for, and run keeps
	// the four arguments in order. Text rather than a name walk, because the point is
	// that nothing else is wired here.
	got := render(t, body.List[0])
	want := "os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))"
	if got != want {
		t.Errorf("main is %s, want %s", got, want)
	}
	// And the argument that carries the questions, named separately so the message says
	// which stream moved.
	runCall := innerRunCall(t, body.List[0])
	names := make([]string, 0, len(runCall.Args))
	for _, a := range runCall.Args {
		names = append(names, render(t, a))
	}
	if strings.Join(names, " ") != "os.Args[1:] os.Stdin os.Stdout os.Stderr" {
		t.Errorf("run(%s): the stdin the answers come from and the stderr the questions go to "+
			"are chosen here and are invisible to every test that enters through run (FR-12, FR-13)",
			strings.Join(names, ", "))
	}
}

// innerRunCall reads the run(...) that main's single os.Exit statement wraps, and fails
// on any other shape: this check exists to notice a change, not to skip one.
func innerRunCall(t *testing.T, stmt ast.Stmt) *ast.CallExpr {
	t.Helper()
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		t.Fatalf("main's statement is %T, want a bare call", stmt)
	}
	outer, ok := expr.X.(*ast.CallExpr)
	if !ok {
		t.Fatalf("main's expression is %T, want os.Exit(...)", expr.X)
	}
	if sel, ok := outer.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Exit" {
		t.Fatalf("main calls something other than os.Exit: %s", render(t, outer.Fun))
	}
	if len(outer.Args) != 1 {
		t.Fatalf("os.Exit has %d arguments, want the one it wraps", len(outer.Args))
	}
	inner, ok := outer.Args[0].(*ast.CallExpr)
	if !ok {
		t.Fatalf("os.Exit wraps %T, want run(...)", outer.Args[0])
	}
	if id, ok := inner.Fun.(*ast.Ident); !ok || id.Name != "run" {
		t.Fatalf("os.Exit wraps %s, want run(...): the body of main must stay a call to run "+
			"(AC-12: all output through run)", render(t, inner.Fun))
	}
	return inner
}

func render(t *testing.T, node any) string {
	t.Helper()
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, token.NewFileSet(), node); err != nil {
		t.Fatalf("render %T: %v", node, err)
	}
	return buf.String()
}
