package builtins

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// Built-in adapter recipes share the host with the CLI and MCP stdio transport.
// Live output routing belongs to cliexec, which also owns worker verbosity.
func TestBuiltinAdaptersDoNotUseProcessStdout(t *testing.T) {
	files, err := filepath.Glob("../*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		switch filepath.Base(filepath.Dir(path)) {
		case "claude", "codex", "opencode", "pi":
		default:
			continue
		}
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for node := range ast.Preorder(file) {
			if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == "Stdout" {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" {
					t.Errorf("%s: route live engine output through cliexec", fset.Position(sel.Pos()))
				}
			}
		}
	}
}
