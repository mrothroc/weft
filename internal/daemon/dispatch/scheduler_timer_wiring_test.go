package dispatch

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func TestSchedulerTimerProductionWiring(t *testing.T) {
	type pin struct {
		file, owner, defaultFunc string
		defaults, uses           int
	}
	pins := map[string]*pin{
		"preparationTimeout":       {file: "preparation.go", owner: "prepareAttempt", defaultFunc: "WithTimeout"},
		"reconcileTimeout":         {file: "scheduler_pass.go", owner: "ReconcileScheduler", defaultFunc: "WithTimeout"},
		"selectionCleanupDeadline": {file: "scheduler_pass.go", owner: "cleanupSchedulerSelection", defaultFunc: "WithDeadline"},
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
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
			constructor := name == "service.go" && fn != nil && fn.Recv == nil && fn.Name.Name == "NewService"
			allowed := make(map[*ast.SelectorExpr]bool)
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CompositeLit:
					if typ, ok := node.Type.(*ast.Ident); ok && typ.Name == "Service" && !constructor {
						t.Errorf("%s: construct Service through NewService", fset.Position(node.Pos()))
					}
				case *ast.KeyValueExpr:
					key, ok := node.Key.(*ast.Ident)
					if !ok || pins[key.Name] == nil {
						break
					}
					p := pins[key.Name]
					value, _ := node.Value.(*ast.SelectorExpr)
					if !constructor || value == nil || value.Sel.Name != p.defaultFunc || !schedulerTimerIdent(value.X, "context") {
						t.Errorf("%s: %s must use context.%s in NewService", fset.Position(node.Pos()), key.Name, p.defaultFunc)
						break
					}
					p.defaults++
				case *ast.CallExpr:
					for _, value := range append([]ast.Expr{node.Fun}, node.Args...) {
						sel, ok := value.(*ast.SelectorExpr)
						if !ok || pins[sel.Sel.Name] == nil {
							continue
						}
						p := pins[sel.Sel.Name]
						if name == p.file && fn != nil && fn.Name.Name == p.owner && schedulerTimerIdent(sel.X, "s") {
							allowed[sel] = true
						}
					}
				case *ast.SelectorExpr:
					if p := pins[node.Sel.Name]; p != nil {
						if allowed[node] {
							p.uses++
						} else {
							t.Errorf("%s: %s referenced outside its timer owner", fset.Position(node.Pos()), node.Sel.Name)
						}
					}
				}
				return true
			})
		}
	}
	for field, p := range pins {
		if p.defaults != 1 || p.uses != 1 {
			t.Errorf("%s: got %d constructor defaults and %d owner uses, want one of each", field, p.defaults, p.uses)
		}
	}
}

func schedulerTimerIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}
