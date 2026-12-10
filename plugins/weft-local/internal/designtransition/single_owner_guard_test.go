package designtransition

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// secondOwners scans production Go under root and reports each place that
// would be a second design-transition runner or a second spelling of the
// design-approval check name:
//   - loading the design lifecycle workflow outside this package;
//   - a transition.GateFunc table that binds design_review_clean outside
//     this package;
//   - the check name as a string literal anywhere but its constant.
func secondOwners(t *testing.T, root string) []string {
	t.Helper()
	const (
		runnerDir     = "internal/designtransition"
		checkNameFile = "internal/designapproval/requirement.go"
		gateName      = "design_review_clean"
	)
	var found []string
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "_generated.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files++
		inRunner := strings.HasPrefix(rel, runnerDir+"/")
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.BasicLit:
				if node.Kind != token.STRING {
					return true
				}
				value, err := strconv.Unquote(node.Value)
				if err != nil {
					return true
				}
				if strings.Contains(value, designapproval.RequiredCheckName) && rel != checkNameFile {
					found = append(found, rel+":"+strconv.Itoa(fset.Position(node.Pos()).Line)+": check name literal; use designapproval.RequiredCheckName")
				}
			case *ast.CompositeLit:
				// A transition gate map that binds design_review_clean is a
				// second runner's gate table.
				m, ok := node.Type.(*ast.MapType)
				if !ok || inRunner {
					return true
				}
				if v, ok := m.Value.(*ast.SelectorExpr); !ok || v.Sel.Name != "GateFunc" {
					return true
				}
				for _, elt := range node.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if key, ok := kv.Key.(*ast.BasicLit); ok && key.Value == strconv.Quote(gateName) {
						found = append(found, rel+":"+strconv.Itoa(fset.Position(key.Pos()).Line)+": design_review_clean bound in a second transition gate table")
					}
				}
			case *ast.CallExpr:
				sel, ok := node.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "MustRead" || len(node.Args) != 1 || inRunner {
					return true
				}
				loadsDesign := false
				switch arg := node.Args[0].(type) {
				case *ast.BasicLit:
					loadsDesign = arg.Value == strconv.Quote(model.DesignProcessName)
				case *ast.SelectorExpr:
					loadsDesign = arg.Sel.Name == "DesignProcessName"
				case *ast.Ident:
					loadsDesign = arg.Name == "DesignProcessName"
				}
				if loadsDesign {
					found = append(found, rel+":"+strconv.Itoa(fset.Position(node.Pos()).Line)+": design lifecycle loaded outside the design-transition runner")
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatalf("scanned no Go files under %s", root)
	}
	return found
}

func pluginRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestDesignTransitionHasOneRunnerAndOneCheckName(t *testing.T) {
	root := pluginRoot(t)
	for _, required := range []string{"internal/designtransition/designtransition.go", "internal/designapproval/requirement.go"} {
		if _, err := os.Stat(filepath.Join(root, required)); err != nil {
			t.Fatalf("guard anchor moved, update the guard: %v", err)
		}
	}
	for _, f := range secondOwners(t, root) {
		t.Error(f)
	}
}

// The scanner must see each kind of second owner; a scanner that finds
// nothing in a tree built to violate it proves nothing about the real tree.
func TestSecondOwnersScannerSeesEachViolation(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/designtransition/ok.go", "package a\nvar _ = workflows.MustRead(\"design-lifecycle\")\nvar _ = map[string]transition.GateFunc{\"design_review_clean\": nil}\n")
	write("internal/designapproval/requirement.go", "package a\nconst RequiredCheckName = \"approved_design_if_required\"\n")
	write("other/declares.go", "package a\nvar _ = map[string]int{\"design_review_clean\": 1}\n")
	write("other/ok_test.go", "package a\nvar _ = \"approved_design_if_required\"\n")
	if got := secondOwners(t, root); len(got) != 0 {
		t.Fatalf("sanctioned owners reported: %v", got)
	}
	write("other/literal.go", "package a\nvar _ = \"x does not satisfy approved_design_if_required\"\n")
	write("other/load_literal.go", "package a\nvar _ = workflows.MustRead(\"design-lifecycle\")\n")
	write("other/load_const.go", "package a\nvar _ = workflows.MustRead(model.DesignProcessName)\n")
	write("other/gate.go", "package a\nvar _ = map[string]transition.GateFunc{\"design_review_clean\": nil}\n")
	got := strings.Join(secondOwners(t, root), "\n")
	for _, want := range []string{"other/literal.go:2: check name literal", "other/load_literal.go:2: design lifecycle loaded", "other/load_const.go:2: design lifecycle loaded", "other/gate.go:2: design_review_clean bound"} {
		if !strings.Contains(got, want) {
			t.Errorf("scanner missed %q in:\n%s", want, got)
		}
	}
}
