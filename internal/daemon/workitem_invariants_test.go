package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var deniedParts = []string{
	"ta" + "sk",
	"rel" + "ease",
	"des" + "ign",
	"jour" + "ney",
	"ep" + "ic",
	"spr" + "int",
	"deci" + "sion",
	"pro" + "ject",
}

func TestWorkItemFilesHaveNoSDLCVocabulary(t *testing.T) {
	for _, path := range workItemFiles(t) {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}

		ast.Inspect(file, func(node ast.Node) bool {
			ident, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			name := strings.ToLower(ident.Name)
			for _, part := range deniedParts {
				if strings.Contains(name, part) {
					pos := fset.Position(ident.Pos())
					t.Fatalf("%s:%d: identifier %q contains denied vocabulary %q", pos.Filename, pos.Line, ident.Name, part)
				}
			}
			return true
		})

		for _, group := range file.Comments {
			for _, comment := range group.List {
				for _, part := range deniedParts {
					re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(part) + `\b`)
					if re.MatchString(comment.Text) {
						pos := fset.Position(comment.Pos())
						t.Fatalf("%s:%d: comment contains denied vocabulary %q", pos.Filename, pos.Line, part)
					}
				}
			}
		}
	}
}

func TestWorkItemFilesHaveNoForbiddenImports(t *testing.T) {
	for _, path := range workItemFiles(t) {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}

		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if strings.HasSuffix(importPath, "/internal/model") || strings.HasSuffix(importPath, "/core/executor") {
				pos := fset.Position(imp.Pos())
				t.Fatalf("%s:%d: forbidden import %q", pos.Filename, pos.Line, importPath)
			}
		}
	}
}

func workItemFiles(t *testing.T) []string {
	t.Helper()

	matches, err := filepath.Glob("workitem*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(matches) == 0 {
		t.Fatal("missing workitem files")
	}

	files := make([]string, 0, len(matches))
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if !info.IsDir() {
			files = append(files, path)
		}
	}
	return files
}
