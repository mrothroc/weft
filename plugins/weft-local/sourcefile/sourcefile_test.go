package sourcefile

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileJSONWireFormat(t *testing.T) {
	file := File{Path: "a/b.go", Content: "x"}

	got, err := json.Marshal(file)
	if err != nil {
		t.Fatalf("Marshal(File) error = %v", err)
	}

	const want = `{"path":"a/b.go","content":"x"}`
	if string(got) != want {
		t.Fatalf("Marshal(File) = %s, want %s", got, want)
	}

	var roundTrip File
	if err := json.Unmarshal(got, &roundTrip); err != nil {
		t.Fatalf("Unmarshal(File) error = %v", err)
	}
	if roundTrip != file {
		t.Fatalf("round trip File = %#v, want %#v", roundTrip, file)
	}
}

func TestNonTestFilesImportNothing(t *testing.T) {
	imports := nonTestImports(t)
	for _, importPath := range imports {
		if strings.Contains(importPath, ".") {
			t.Fatalf("non-test import %q is not stdlib-only", importPath)
		}
	}
	if len(imports) != 0 {
		t.Fatalf("sourcefile non-test files must import nothing, got %v", imports)
	}
}

func nonTestImports(t *testing.T) []string {
	t.Helper()

	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob package files: %v", err)
	}

	fset := token.NewFileSet()
	var imports []string
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s imports: %v", path, err)
		}
		for _, spec := range file.Imports {
			imports = append(imports, strings.Trim(spec.Path.Value, `"`))
		}
	}
	return imports
}
