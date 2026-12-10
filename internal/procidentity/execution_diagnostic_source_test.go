package procidentity

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// This guard checks method placement and forbidden diagnostic readers, not all
// possible indirect runtime activity in an OS census.
func TestCensusDiagnosticSourceBoundaries(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			fn, ok := n.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "CensusWithDiagnostics" {
				return true
			}
			if !strings.HasSuffix(path, "_darwin.go") || !strings.HasPrefix(string(raw), "//go:build darwin\n") {
				t.Errorf("optional native method not Darwin-tagged: %s", path)
			}
			return true
		})
		if strings.Contains(string(raw), "var _ execproc.ProcessCensusDiagnosticProbe") && (!strings.HasSuffix(path, "_darwin.go") || !strings.HasPrefix(string(raw), "//go:build darwin\n")) {
			t.Errorf("implementation assertion not Darwin-tagged: %s", path)
		}
		if strings.Contains(path, "diagnostic") || path == "execution_census_darwin.go" || path == "execution_snapshot_darwin.go" {
			for _, im := range f.Imports {
				value, _ := strconv.Unquote(im.Path.Value)
				if value == "runtime/metrics" {
					t.Errorf("blocking metrics reader in %s", path)
				}
			}
			if strings.Contains(string(raw), "ReadMemStats") {
				t.Errorf("replacement metrics reader in %s", path)
			}
		}
	}
}
