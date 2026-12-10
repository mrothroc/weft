//go:build unix

package cliartifact

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// A source contract for the real lifecycle, including an ExitError whose
// unwrapped error does not expose the caller's expired context.
func bR25CheckExecAdmissionSource(raw []byte) error {
	tree, err := parser.ParseFile(token.NewFileSet(), "reaped.go", raw, 0)
	if err != nil {
		return err
	}
	text := func(n ast.Node) string {
		var b bytes.Buffer
		if err := format.Node(&b, token.NewFileSet(), n); err != nil {
			return ""
		}
		return b.String()
	}
	blocked := func(s ast.Stmt) bool {
		branch, ok := s.(*ast.IfStmt)
		if !ok || text(branch.Cond) != "errors.Is(ctx.Err(), context.DeadlineExceeded)" || len(branch.Body.List) != 1 {
			return false
		}
		expr, ok := branch.Body.List[0].(*ast.ExprStmt)
		if !ok {
			return false
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok || text(call.Fun) != "t.Fatalf" || len(call.Args) < 1 {
			return false
		}
		literal, ok := call.Args[0].(*ast.BasicLit)
		if !ok {
			return false
		}
		message, err := strconv.Unquote(literal.Value)
		return err == nil && strings.HasPrefix(message, "BLOCKED: R25 exec-admission hang guard expired")
	}
	for _, decl := range tree.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "testBR25ReapedRefusal" {
			continue
		}
		scope, limit, bound, classified := false, false, false, 0
		for _, stmt := range fn.Body.List {
			if a, ok := stmt.(*ast.AssignStmt); ok && len(a.Lhs) == 1 && len(a.Rhs) == 1 {
				if text(a.Lhs[0]) == "a.ExecAdmission" {
					scope = text(a.Rhs[0]) == "bR25ReapedExecAdmission"
				}
				if text(a.Lhs[0]) == "a.Limit" {
					limit = text(a.Rhs[0]) == "shimExecHangGuard"
				}
			}
			branch, ok := stmt.(*ast.IfStmt)
			if !ok {
				continue
			}
			if blocked(stmt) {
				classified++
				continue
			}
			init, ok := branch.Init.(*ast.AssignStmt)
			if !ok || len(init.Rhs) != 1 {
				continue
			}
			call, ok := init.Rhs[0].(*ast.CallExpr)
			if !ok {
				continue
			}
			switch text(call.Fun) {
			case "bR25EngineBounds":
				bound = len(call.Args) == 1 && text(call.Args[0]) == "shimExecHangGuard"
			case "execproc.StartObserved", "execproc.WaitObserved":
				if len(branch.Body.List) == 0 || !blocked(branch.Body.List[0]) {
					return fmt.Errorf("r25_refused: missing caller-context exec-admission classification")
				}
				classified++
			}
		}
		if !scope || !limit || !bound {
			return fmt.Errorf("r25_refused: missing scoped exec-admission allowance")
		}
		if classified != 3 {
			return fmt.Errorf("r25_refused: missing caller-context exec-admission classification")
		}
		return nil
	}
	return fmt.Errorf("r25_refused: missing reaped-refusal lifecycle")
}

func testBR25ExecAdmissionSource(t *testing.T) {
	raw, err := os.ReadFile(RepositoryPath("internal/testutil/cliartifact/phase2_b_r25_bounds_unix_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := bR25CheckExecAdmissionSource(raw); err != nil {
		t.Fatal(err)
	}
	if !bR25AllowedLifecycleCall("testBR25ReapedRefusal", "context.Context.Err", true) {
		t.Fatal("r25_refused: caller context error not allowlisted")
	}
	// The classifier must read the caller context, not the returned ExitError.
	bad := strings.ReplaceAll(string(raw), "errors.Is(ctx.Err(), context.DeadlineExceeded)", "errors.Is(err, context.DeadlineExceeded)")
	if bad == string(raw) {
		t.Fatal("classification mutation did not apply")
	}
	if err := bR25CheckExecAdmissionSource([]byte(bad)); err == nil || err.Error() != "r25_refused: missing caller-context exec-admission classification" {
		t.Fatalf("r25_refused: ExitError-only classification admitted: %v", err)
	} else {
		t.Log("WATCHED", err)
	}
}
