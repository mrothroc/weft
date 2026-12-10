package weftlocal

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// TestDesignCreateConstructionSitesThreadAuthor is the population-closure
// guard. Every production model.CreateDesign construction is enumerated here;
// adding a new surface makes the test fail until that surface deliberately
// handles Author. Import remains allowed to pass an empty historical value, but
// it must still name Author explicitly so replay cannot silently drop evidence.
func TestDesignCreateConstructionSitesThreadAuthor(t *testing.T) {
	t.Parallel()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller could not locate test file")
	}
	pluginRoot := filepath.Dir(thisFile)
	expected := map[string]struct {
		count          int
		requiresAuthor bool
	}{
		// handlers_design.go:registerDesignCRUDHandlers is deliberately ABSENT.
		// The MCP create/store path no longer builds model.CreateDesign itself:
		// it resolves an author, hands it to the shared designs handler, and that
		// handler calls internal/shareddesigns/adapter.go:CreateDesign (the
		// enumerated site below) to do the construction. An entry with count 0
		// would assert nothing; removing it means a model.CreateDesign that
		// REAPPEARS in that function fails as UNENUMERATED, which is the closure
		// property this guard exists for.
		//
		// Dropping the entry would otherwise open a gap — nothing would check
		// that the handler still resolves and passes an author, and the adapter
		// would keep naming Author while passing an empty one — so the hand-off
		// itself is enumerated in expectedAuthorHandoffs below.
		"handlers_interchange_import.go:importInterchangeEnvelope": {count: 1, requiresAuthor: true},
		"entityservice/designs.go:create":                          {count: 1, requiresAuthor: true},
		"entityservice/designs.go:validate":                        {count: 1, requiresAuthor: false},
		"internal/shareddesigns/adapter.go:CreateDesign":           {count: 1, requiresAuthor: true},
		"internal/service/artifact_hooks.go:Invoke":                {count: 1, requiresAuthor: true},
	}
	// expectedAuthorHandoffs enumerates the production sites that hand a
	// resolved author INTO the shared designs handler, and requires each to name
	// Author explicitly.
	expectedAuthorHandoffs := map[string]int{
		"handlers_design.go:registerDesignCRUDHandlers": 1,
	}
	seenHandoffs := make(map[string]int, len(expectedAuthorHandoffs))
	seen := make(map[string]int, len(expected))
	var findings []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(pluginRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(pluginRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := rel + ":" + fn.Name.Name
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				literal, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if isSharedCreateParamsType(literal.Type) {
					seenHandoffs[key]++
					if _, known := expectedAuthorHandoffs[key]; !known {
						findings = append(findings, key+" is an unenumerated shared designs CreateParams construction")
						return true
					}
					if !compositeNamesField(literal, "Author") {
						findings = append(findings,
							fset.Position(literal.Pos()).String()+" hands designs.CreateParams to the shared handler without Author")
					}
					return true
				}
				if !isCreateDesignType(literal.Type) {
					return true
				}
				seen[key]++
				rule, known := expected[key]
				if !known {
					findings = append(findings, key+" is an unenumerated model.CreateDesign construction")
					return true
				}
				if rule.requiresAuthor && !compositeNamesField(literal, "Author") {
					position := fset.Position(literal.Pos())
					findings = append(findings, position.String()+" constructs model.CreateDesign without Author")
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan production design constructors: %v", err)
	}
	for key, rule := range expected {
		if seen[key] != rule.count {
			findings = append(findings, key+" constructor count changed")
		}
	}
	for key, want := range expectedAuthorHandoffs {
		if seenHandoffs[key] != want {
			findings = append(findings, key+" shared-handler author hand-off count changed")
		}
	}
	if len(findings) > 0 {
		sort.Strings(findings)
		t.Fatalf("design authorship creation-surface closure failed:\n%s", strings.Join(findings, "\n"))
	}
}

func isCreateDesignType(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "CreateDesign"
}

func compositeNamesField(literal *ast.CompositeLit, field string) bool {
	for _, element := range literal.Elts {
		kv, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		ident, ok := kv.Key.(*ast.Ident)
		if ok && ident.Name == field {
			return true
		}
	}
	return false
}

// isSharedCreateParamsType matches the shared designs handler's CreateParams
// composite literal — the struct that carries a resolved author from a plugin
// handler into sharedhandlers/designs.
func isSharedCreateParamsType(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "CreateParams"
}
