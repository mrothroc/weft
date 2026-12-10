package review

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestReasonConstantsReExported is a derived guard, not a hand-maintained
// list: it discovers every exported "Reason*" constant in the canonical
// internal/review package and requires the facade to re-export each one as
// `<Name> = internalreview.<Name>`. Adding a new reason to score.go without
// re-exporting it here fails this test.
//
// The files are located relative to this test file, never by an absolute
// path, so the test keeps working from any checkout or worktree.
func TestReasonConstantsReExported(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("runtime.Caller(0) failed: cannot locate the test file")
	}
	pkgDir := filepath.Dir(thisFile)

	canonicalPath := filepath.Join(pkgDir, "..", "internal", "review", "score.go")
	facadePath := filepath.Join(pkgDir, "review.go")

	canonical := parseReasonConstants(t, canonicalPath)
	if len(canonical) == 0 {
		t.Fatalf("degenerate scan: found ZERO exported Reason constants in %s; the guard would pass vacuously", canonicalPath)
	}

	reexported := parseReExports(t, facadePath)

	for _, name := range canonical {
		want := name + " = internalreview." + name
		if !reexported[want] {
			t.Fatalf("plugins/weft-local/review/review.go does not re-export %s from internal/review; expected the declaration %q", name, want)
		}
	}
}

// parseReasonConstants returns the names of every exported const declared in
// the file at path whose name starts with "Reason".
func parseReasonConstants(t *testing.T, path string) []string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	var names []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, ident := range vs.Names {
				name := ident.Name
				if !ast.IsExported(name) || !strings.HasPrefix(name, "Reason") {
					continue
				}
				names = append(names, name)
			}
		}
	}
	return names
}

// parseReExports returns the set of normalized const declarations of the form
// "<Name> = internalreview.<Name>" declared in the file at path.
func parseReExports(t *testing.T, path string) map[string]bool {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	found := map[string]bool{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				sel, ok := vs.Values[i].(*ast.SelectorExpr)
				if !ok {
					continue
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok {
					continue
				}
				found[ident.Name+" = "+pkg.Name+"."+sel.Sel.Name] = true
			}
		}
	}
	return found
}
