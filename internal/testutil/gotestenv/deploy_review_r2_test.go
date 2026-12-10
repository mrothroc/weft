package gotestenv

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestNoTelemetryRejectsExactEnvironmentNameComparisons(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "telemetry.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{"HOME": true, "GO_TELEMETRY_CHILD": true, "XDG_CONFIG_HOME": true, "APPDATA": true, "TEST_TELEMETRY_DIR": true}
	ast.Inspect(file, func(n ast.Node) bool {
		comparison, ok := n.(*ast.BinaryExpr)
		if !ok || comparison.Op != token.EQL {
			return true
		}
		key, ok := comparison.X.(*ast.Ident)
		if !ok || key.Name != "key" {
			return true
		}
		literal, ok := comparison.Y.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		name, err := strconv.Unquote(literal.Value)
		if err == nil && names[name] {
			t.Errorf("environment key %s uses an exact comparison without platform rules", name)
		}
		return true
	})
}
