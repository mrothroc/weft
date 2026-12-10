package worker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func TestWorkspaceCloseTimerProductionWiring(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	const field = "newCloseTimer"
	fset := token.NewFileSet()
	defaults := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			constructor := name == "workspace_renewal.go" && fn != nil && fn.Name.Name == "newLeaseRenewalObserver" && fn.Recv == nil
			closeWait := name == "workspace_renewal.go" && fn != nil && fn.Name.Name == "closeSubscription" && fn.Recv != nil
			var timerCall *ast.SelectorExpr
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CompositeLit:
					if typ, ok := node.Type.(*ast.Ident); ok && typ.Name == "leaseRenewalObserver" && !constructor {
						t.Errorf("%s: production observer must be initialized by its constructor", fset.Position(node.Pos()))
					}
				case *ast.KeyValueExpr:
					if key, ok := node.Key.(*ast.Ident); ok && key.Name == field {
						value, ok := node.Value.(*ast.Ident)
						if !constructor || !ok || value.Name != "newWorkspaceCloseTimer" {
							t.Errorf("%s: production close timer assignment must be the constructor's real timer default", fset.Position(node.Pos()))
						} else {
							defaults++
						}
					}
				case *ast.CallExpr:
					if sel, ok := node.Fun.(*ast.SelectorExpr); ok && closeWait && sel.Sel.Name == field {
						timerCall = sel
					}
				case *ast.SelectorExpr:
					// Allow invocation at the close wait. Every other reference could
					// reassign the factory or pass its address to another owner.
					if node.Sel.Name == field && node != timerCall {
						t.Errorf("%s: production close timer assignment or reference outside its close wait", fset.Position(node.Pos()))
					}
				}
				return true
			})
		}
	}
	if defaults != 1 {
		t.Errorf("real close timer constructor defaults=%d, want one", defaults)
	}
}
