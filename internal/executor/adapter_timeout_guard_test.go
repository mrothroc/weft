package executor

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// This is a syntax guard over process Timeout assignments, not arbitrary data flow.
func TestAdapterProcessTimeoutSources(t *testing.T) {
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	source := root.FS()
	for _, dir := range []string{"codex", "pi", "opencode", "claude", "stdio", "cliexec"} {
		err := fs.WalkDir(source, dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			raw, err := fs.ReadFile(source, path)
			if err != nil {
				return err
			}
			for _, where := range adapterLiteralTimeouts(t, string(raw)) {
				t.Errorf("%s: hard-coded process timeout at %s", path, where)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
func adapterLiteralTimeouts(t *testing.T, source string) []string {
	t.Helper()
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "fixture.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	literal := func(e ast.Expr) bool {
		switch e.(type) {
		case *ast.BinaryExpr, *ast.BasicLit:
			return true
		}
		return false
	}
	ast.Inspect(f, func(n ast.Node) bool {
		var value ast.Expr
		switch x := n.(type) {
		case *ast.CallExpr:
			if selector, ok := x.Fun.(*ast.SelectorExpr); ok && (selector.Sel.Name == "WithTimeout" || selector.Sel.Name == "WithDeadline") {
				found = append(found, fs.Position(x.Pos()).String())
			}

		case *ast.KeyValueExpr:
			if key, ok := x.Key.(*ast.Ident); ok && key.Name == "Timeout" {
				value = x.Value
			}
		case *ast.AssignStmt:
			if len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				if s, ok := x.Lhs[0].(*ast.SelectorExpr); ok && s.Sel.Name == "Timeout" {
					value = x.Rhs[0]
				}
			}
		case *ast.ValueSpec:
			for _, name := range x.Names {
				if name.Name == "workerTimeout" && len(x.Values) > 0 {
					value = x.Values[0]
				}
			}
		}
		if value != nil && literal(value) {
			if i, ok := value.(*ast.BasicLit); !ok || i.Value != "0" {
				found = append(found, fs.Position(value.Pos()).String())
			}
		}
		return true
	})
	return found
}
func TestAdapterProcessTimeoutSourcesControls(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
	}{
		{`var a = struct{Timeout int}{Timeout: 10 * time.Minute}`, 1},
		{`func f(){ config.Timeout = 10 * time.Minute }`, 1},
		{`const workerTimeout = 60 * time.Minute`, 1},
		{`func f(){ context.WithTimeout(ctx, limit) }`, 1},
		{`var a = struct{Timeout int}{Timeout: cfg.ExecutionTimeout}`, 0},
		{`var a = struct{Timeout int}{Timeout: 0}`, 0},
	} {
		if got := len(adapterLiteralTimeouts(t, "package fixture\n"+tc.body)); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.body, got, tc.want)
		}
	}
}

// The registry-derived recipe guard covers delegation; this seam pins the two
// process owners' engine-policy selection independently of adapter names.
func TestAdapterTerminationPolicyGuard(t *testing.T) {
	for _, name := range []string{"cliexec/cliexec.go", "stdio/executor.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		ast.Inspect(file, func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "TerminationPolicy" {
					if s, ok := kv.Value.(*ast.SelectorExpr); ok && s.Sel.Name == "EngineTermination" {
						found = true
					}
				}
			}
			if call, ok := n.(*ast.CallExpr); ok {
				if s, ok := call.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "ConfigureCommand" && len(call.Args) == 2 {
					if p, ok := call.Args[1].(*ast.SelectorExpr); ok && p.Sel.Name == "EngineTermination" {
						found = true
					}
				}
			}
			return true
		})
		if !found {
			t.Errorf("%s: engine launch bypasses shared termination policy", name)
		}
	}
}
