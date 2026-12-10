package sqliteguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func TestSourceRetryTimerProductionWiring(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "snapshot.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var defaults, arms, reads int
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "withSourceModeEffect" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) == 1 && sourceRetryIdent(n.Lhs[0], "newTimer") {
					if len(n.Rhs) == 1 && sourceRetrySelector(n.Rhs[0], "time", "NewTimer") {
						defaults++
					} else {
						t.Error("retry timer must use its real default")
					}
				}
			case *ast.CallExpr:
				if sourceRetryIdent(n.Fun, "newTimer") && len(n.Args) == 1 && sourceRetryIdent(n.Args[0], "delay") {
					arms++
				}
				if sourceRetrySelector(n.Fun, "execproc", "TimeoutSourceFromContext") && len(n.Args) == 2 {
					tag, ok := n.Args[1].(*ast.BasicLit)
					if ok && tag.Value == `"sqlite-wal-retry"` {
						reads++
					}
				}
			}
			return true
		})
	}
	if defaults != 1 || arms != 1 || reads != 1 {
		t.Errorf("source retry wiring: defaults=%d arms=%d reads=%d, want one of each", defaults, arms, reads)
	}
}

func sourceRetryIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

func sourceRetrySelector(expr ast.Expr, packageName, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == name && sourceRetryIdent(sel.X, packageName)
}
