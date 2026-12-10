package gitcompat

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func TestVersionProbeProductionWiring(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	const hook = "runVersionProbe"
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
			probe := name == "check.go" && fn != nil && fn.Name.Name == "probe" && fn.Recv == nil
			gen, _ := decl.(*ast.GenDecl)
			var defaultName, callName *ast.Ident
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.ValueSpec:
					if name != "check.go" || gen == nil || gen.Tok != token.VAR || len(node.Names) != 1 || len(node.Values) != 1 || node.Names[0].Name != hook {
						break
					}
					value, ok := node.Values[0].(*ast.SelectorExpr)
					if !ok || value.Sel.Name != "Run" {
						break
					}
					if pkg, ok := value.X.(*ast.Ident); ok && pkg.Name == "execproc" {
						defaultName = node.Names[0]
						defaults++
					}
				case *ast.CallExpr:
					if ident, ok := node.Fun.(*ast.Ident); ok && probe && ident.Name == hook {
						callName = ident
					}
				case *ast.Ident:
					if node.Name == hook && node != defaultName && node != callName {
						t.Errorf("%s: production probe hook assignment or reference outside its real timer declaration and probe call", fset.Position(node.Pos()))
					}
				}
				return true
			})
		}
	}
	if defaults != 1 {
		t.Errorf("real version probe defaults=%d, want one", defaults)
	}
}
