package integration_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestImportGraphBoundaries(t *testing.T) {
	t.Parallel()

	repoRoot := mustRepoRoot(t)

	checks := []importBoundaryCheck{
		{
			name:         "core packages must not import internal packages",
			rootDir:      filepath.Join(repoRoot, "core"),
			forbidden:    []string{"wefthq.dev/weft/internal/"},
			allowInTests: true,
		},
		{
			name:         "internal/process must not import plugin packages",
			rootDir:      filepath.Join(repoRoot, "internal", "process"),
			forbidden:    []string{"wefthq.dev/weft/internal/plugin/"},
			allowInTests: true,
		},
		{
			name:         "internal/process must not import weft-local implementation",
			rootDir:      filepath.Join(repoRoot, "internal", "process"),
			forbidden:    []string{"wefthq.dev/weft/plugins/weft-local"},
			allowInTests: true,
		},
	}

	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			violations := scanImportBoundary(t, check)
			if len(violations) == 0 {
				return
			}
			for _, violation := range violations {
				t.Errorf("%s imports %s via %s", violation.file, violation.importPath, violation.spec)
			}
		})
	}
}

type importBoundaryCheck struct {
	name         string
	rootDir      string
	forbidden    []string
	allowInTests bool
}

type importViolation struct {
	file       string
	importPath string
	spec       string
}

func scanImportBoundary(t *testing.T, check importBoundaryCheck) []importViolation {
	t.Helper()

	var violations []importViolation
	fset := token.NewFileSet()

	err := filepath.WalkDir(check.rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if check.allowInTests && strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Fatalf("parse imports from %s: %v", path, parseErr)
		}

		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, "\"")
			for _, forbidden := range check.forbidden {
				if strings.HasPrefix(importPath, forbidden) {
					rel, relErr := filepath.Rel(check.rootDir, path)
					if relErr != nil {
						rel = path
					}
					violations = append(violations, importViolation{
						file:       filepath.ToSlash(rel),
						importPath: importPath,
						spec:       renderImportSpec(imp),
					})
				}
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", check.rootDir, err)
	}

	return violations
}

func renderImportSpec(imp *ast.ImportSpec) string {
	if imp.Name != nil {
		return imp.Name.Name + " " + imp.Path.Value
	}
	return imp.Path.Value
}

func mustRepoRoot(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
