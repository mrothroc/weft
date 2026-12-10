//go:build unix

package cliartifact

import (
	"fmt"
	"go/ast"
	"go/token"
)

// Closed boundary, not general call-graph/func-value resolution. The two roots
// may call only these existing direct functions and methods. Same-package
// helpers are explicit trusted function boundaries (their bodies are not in
// this allowlist); a source-local variable shadow is refused. E1/E2 alone allow
// the two precisely bound func values checked by bR25BindLifecycle.
func bR25AllowedLifecycleCall(root, name string, afterWait bool) bool {
	common := map[string]bool{
		"context.WithTimeout": true, "context.WithCancel": true,
		"os/exec.CommandContext":              true,
		bR25Core + "WithProcessIdentityProbe": true, bR25Core + "WithProcessEvidenceCollector": true,
		bR25Core + "ConfigureCommand": true, bR25Core + "StartObserved": true, bR25Core + "WaitObserved": true,
		"*testing.T.Helper": true, "*testing.T.Context": true,
	}
	if root == "bR25Observed" {
		if name == "bytes.Buffer.Bytes" || name == "bytes.Buffer.String" {
			return true
		}
	} else {
		// These are the only extra direct boundaries used by the real-reap probe.
		extra := map[string]bool{
			"cliartifact.bR25EngineBounds": true, "cliartifact.bNewAdmission": true,
			"cliartifact.bCompile": true, "cliartifact.bGuardianSource": true,
			"bAdmission.check": true,
			"*testing.T.Fatal": true, "*testing.T.Fatalf": true, "*testing.T.Log": true,
			"errors.Is": true, "error.Error": true,
			// A killed child can return ExitError; classify expiry from the
			// E1-bound caller context, never from that process error alone.
			"context.Context.Err":        true,
			"cliartifact.bR25CheckDrain": true, "encoding/json.Marshal": true, "builtin.string": true,
		}
		if extra[name] {
			if afterWait && (name == "cliartifact.bR25EngineBounds" || name == "cliartifact.bNewAdmission" || name == "cliartifact.bCompile" || name == "cliartifact.bGuardianSource" || name == "bAdmission.check") {
				return false
			}
			return true
		}
	}
	return common[name] && !afterWait
}

func bR25SyntaxType(f *ast.File, expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		return "*" + bR25SyntaxType(f, star.X)
	}
	if name := bR25PackageSelector(f, expr); name != "" {
		return name
	}
	if id, ok := expr.(*ast.Ident); ok && (id.Name == "bAdmission" || id.Name == "error") {
		return id.Name
	}
	return ""
}
func bR25LifecycleTypes(f *ast.File, fn *ast.FuncDecl, b bR25LifecycleBindings) map[*ast.Ident]string {
	types := map[*ast.Ident]string{}
	for _, list := range []*ast.FieldList{fn.Type.Params, fn.Type.Results} {
		if list != nil {
			for _, field := range list.List {
				for _, id := range field.Names {
					if id != nil {
						types[id] = bR25SyntaxType(f, field.Type)
					}
				}
			}
		}
	}
	types[b.command] = "*os/exec.Cmd"
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		// Only the context produced by the already-validated E1 binding gains
		// this type; no arbitrary receiver or method-value resolution is added.
		if a, ok := n.(*ast.AssignStmt); ok && len(a.Lhs) == 2 && len(a.Rhs) == 1 && a.Rhs[0] == b.contextProducer {
			if id, ok := a.Lhs[0].(*ast.Ident); ok {
				types[id] = "context.Context"
			}
		}
		if value, ok := n.(*ast.ValueSpec); ok {
			for _, id := range value.Names {
				if id != nil {
					types[id] = bR25SyntaxType(f, value.Type)
				}
			}
		}
		if a, ok := n.(*ast.AssignStmt); ok && a.Tok == token.DEFINE && len(a.Lhs) == 1 && len(a.Rhs) == 1 {
			if id, ok := a.Lhs[0].(*ast.Ident); ok {
				if call, ok := a.Rhs[0].(*ast.CallExpr); ok {
					if call == b.late {
						types[id] = "error"
					}
					if callee, ok := call.Fun.(*ast.Ident); ok && callee.Name == "bNewAdmission" && bR25FunctionBinding(f, callee) {
						types[id] = "bAdmission"
					}
				}
			}
		}
		return true
	})
	return types
}
func bR25DirectLifecycleCall(f *ast.File, call *ast.CallExpr, types map[*ast.Ident]string) (string, error) {
	fail := func() (string, error) { return "", fmt.Errorf("r25_refused: lifecycle indirect or unlisted callee") }
	switch callee := call.Fun.(type) {
	case *ast.Ident:
		if callee.Name == "string" && bR25NameBinding(f, callee) == nil {
			return "builtin.string", nil
		}
		if !bR25FunctionBinding(f, callee) {
			return fail()
		}
		return "cliartifact." + callee.Name, nil
	case *ast.SelectorExpr:
		if name := bR25PackageSelector(f, callee); name != "" {
			return name, nil
		}
		if receiver, ok := callee.X.(*ast.Ident); ok {
			if typ := types[bR25NameBinding(f, receiver)]; typ != "" {
				return typ + "." + callee.Sel.Name, nil
			}
		}
	}
	return fail()
}
func bR25ClosedLifecycle(f *ast.File, fn *ast.FuncDecl, refusal bool) error {
	b, err := bR25BindLifecycle(f, fn, refusal)
	if err != nil {
		return err
	}
	types := bR25LifecycleTypes(f, fn, b)
	var violation error
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			violation = fmt.Errorf("r25_refused: lifecycle closure")
		}
		return true
	})
	if violation != nil {
		return violation
	}
	for _, call := range b.calls {
		if call == b.cleanup || call == b.late {
			continue
		} // exactly E1 and E2, no name fallback
		name, err := bR25DirectLifecycleCall(f, call, types)
		if err != nil {
			return err
		}
		if (name == "context.WithTimeout" || name == "context.WithCancel") && call != b.contextProducer {
			return fmt.Errorf("r25_refused: unbound context factory")
		}
		if name == "os/exec.CommandContext" && call != b.commandProducer {
			return fmt.Errorf("r25_refused: unbound command factory")
		}
		if !bR25AllowedLifecycleCall(fn.Name.Name, name, call.Pos() > b.wait.Pos()) {
			return fmt.Errorf("r25_refused: lifecycle callee %s in %s", name, fn.Name.Name)
		}
	}
	return nil
}
