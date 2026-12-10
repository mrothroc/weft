package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

func TestSchedulerProducer_ProductionComposition(t *testing.T) {
	path := filepath.Join("..", "cli", "daemon_runtime.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, producer := false, false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "defaultDaemonRunner" {
			continue
		}
		found = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			owner, ok := selector.X.(*ast.Ident)
			if !ok || owner.Name != "daemon" {
				return true
			}
			if selector.Sel.Name == "New" {
				t.Error("production still composes the in-process legacy daemon")
			}
			producer = producer || selector.Sel.Name == "NewProducer"
			return true
		})
	}
	if !found || !producer {
		t.Fatal("production does not submit through the Service producer")
	}
}
