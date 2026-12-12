package sqlite

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func TestWALOpenTimerProductionWiring(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sqlite.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var defaults, sites, transplants int
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == "walTimeout" {
						if fn.Name.Name == "NewWithContext" && len(n.Rhs) == len(n.Lhs) && walTimerSelector(n.Rhs[i], "context", "WithTimeout") {
							defaults++
						} else {
							t.Error("WAL timer must be assigned to context.WithTimeout in NewWithContext")
						}
					}
				}
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "walOpenContext" {
					if fn.Name.Name == "NewWithContext" && len(n.Args) == 3 {
						timer, ok := n.Args[2].(*ast.Ident)
						if ok && timer.Name == "walTimeout" {
							sites++
						}
					}
				}
				if walTimerSelector(n.Fun, "execproc", "OwnedTimeoutSourceContext") && fn.Name.Name == "walOpenContext" && len(n.Args) == 4 {
					base, ok := n.Args[0].(*ast.CompositeLit)
					first, f := n.Args[2].(*ast.BasicLit)
					second, s := n.Args[3].(*ast.BasicLit)
					if ok && f && s && first.Value == `"sqlite-wal-open"` && second.Value == `"sqlite-wal-retry"` {
						if typ, ok := base.Type.(*ast.Ident); ok && typ.Name == "openDeadlineContext" {
							transplants++
						}
					}
				}
			}
			return true
		})
	}
	if defaults != 1 || sites != 1 || transplants != 1 {
		t.Errorf("WAL pin: defaults=%d sites=%d value-stripping transplants with both exact tags=%d; want one of each", defaults, sites, transplants)
	}
}

func walTimerSelector(expr ast.Expr, packageName, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == packageName
}
