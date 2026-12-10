package placement

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestADR0020NormalizeSeesOnlyTheRequestedValue pins the structural half of
// "Placement must not be inferred from credentials or storage mode": this
// package can reach nothing but the value it is handed. Its production files
// import only fmt, declare no package state, and Normalize takes exactly one
// string. A change that consulted the environment, configuration, credentials
// or a store would have to break one of the three.
func TestADR0020NormalizeSeesOnlyTheRequestedValue(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	scanned, normalize := 0, 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for _, spec := range file.Imports {
			if path, _ := strconv.Unquote(spec.Path.Value); path != "fmt" {
				t.Errorf("%s imports %q; placement may depend on nothing but the requested value", name, path)
			}
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok == token.VAR {
					t.Errorf("%s declares package state; placement must be a pure function of the request", name)
				}
			case *ast.FuncDecl:
				if d.Name.Name != "Normalize" || d.Recv != nil {
					continue
				}
				normalize++
				params := d.Type.Params.List
				if len(params) != 1 || len(params[0].Names) != 1 {
					t.Errorf("Normalize must take exactly the requested value")
					continue
				}
				if kind, ok := params[0].Type.(*ast.Ident); !ok || kind.Name != "string" {
					t.Errorf("Normalize must take the requested value as a string")
				}
			}
		}
	}
	if scanned == 0 || normalize != 1 {
		t.Fatalf("scanned %d production files and found %d Normalize declarations; the guard would pass on anything", scanned, normalize)
	}
}
