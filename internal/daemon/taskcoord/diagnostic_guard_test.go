package taskcoord

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"
)

// Direct identifiers and literal keys only; computed strings/data flow need review.
func TestReporterHasNoDiagnosticMetadataTunnel(t *testing.T) {
	checkTestReporterHasNoDiagnosticMetadataTunnel(t, os.DirFS("."))
}

func checkTestReporterHasNoDiagnosticMetadataTunnel(t *testing.T, corpus fs.FS) {
	t.Helper()
	for _, dir := range []string{"."} {
		paths, err := fs.Glob(corpus, path.Join(dir, "*.go"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("guard corpus %s: %v", dir, err)
		}
		for _, name := range paths {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			source, err := fs.ReadFile(corpus, name)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "WithFailureDiagnostic" || id.Name == "FailureDiagnosticFromContext" || id.Name == "failureDiagnosticKey") {
					t.Errorf("diagnostic context tunnel in %s", path.Base(name))
				}
				if lit, ok := n.(*ast.BasicLit); ok && (lit.Value == `"failure_message"` || lit.Value == `"failure_message_truncated"`) {
					t.Errorf("diagnostic metadata tunnel in %s", path.Base(name))
				}
				return true
			})
		}
	}
}
