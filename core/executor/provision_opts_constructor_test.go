package executor

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
)

// This lexical guard covers direct ProvisionOpts literals, conversions and new
// expressions in production core source, including files with inactive build tags.
// It does not resolve aliases or prove data flow. Test expectation literals are
// independent characterization and are excluded from its production-only scope.
func TestCoreProvisionOptsConstructorsUseSharedProjection(t *testing.T) {
	reader, err := os.OpenRoot("..")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	sourceFS := reader.FS()
	sources := map[string]string{}
	err = fs.WalkDir(sourceFS, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := fs.ReadFile(sourceFS, path)
		if err != nil {
			return err
		}
		sources[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) == 0 {
		t.Fatal("production core source corpus is empty")
	}
	for _, problem := range provisionConstructorProblems(sources) {
		t.Error(problem)
	}

	owner := "package executor; func ProvisionOptsFromLease() ProvisionOpts { return ProvisionOpts{} }"
	for _, tc := range []struct{ name, path, source, want string }{
		{"owner", "executor/provision_opts.go", owner, ""},
		{"independent test literal", "executor/expected_test.go", "package executor; var expected = ProvisionOpts{}", ""},
		{"second literal", "worker/bypass.go", "package worker; var opts = executor.ProvisionOpts{}", "constructor outside ProvisionOptsFromLease"},
		{"inactive tagged literal", "worker/tagged.go", "//go:build excluded_probe\n\npackage worker; var opts = executor.ProvisionOpts{}", "constructor outside ProvisionOptsFromLease"},
		{"conversion", "worker/bypass.go", "package worker; func bypass(v any) { _ = executor.ProvisionOpts(v) }", "constructor outside ProvisionOptsFromLease"},
		{"allocation", "worker/bypass.go", "package worker; var opts = new(executor.ProvisionOpts)", "constructor outside ProvisionOptsFromLease"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]string{"executor/provision_opts.go": owner}
			input[tc.path] = tc.source
			problems := provisionConstructorProblems(input)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("compliant input rejected: %v", problems)
				}
			} else if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("negative control did not reject %s: %v", tc.name, problems)
			}
		})
	}
	t.Run("renamed projection", func(t *testing.T) {
		problems := provisionConstructorProblems(map[string]string{"executor/provision_opts.go": strings.ReplaceAll(owner, "ProvisionOptsFromLease", "OtherProjection")})
		if !strings.Contains(strings.Join(problems, "\n"), "projection declarations = 0 want 1") {
			t.Fatalf("renamed projection escaped guard: %v", problems)
		}
	})
	t.Run("empty corpus", func(t *testing.T) {
		if len(provisionConstructorProblems(nil)) == 0 {
			t.Fatal("empty corpus escaped ownership control")
		}
	})
}

func provisionConstructorProblems(sources map[string]string) []string {
	paths := make([]string, 0, len(sources))
	for path := range sources {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var problems []string
	declarations, constructors := 0, 0
	for _, path := range paths {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, sources[path], 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for _, decl := range file.Decls {
			fn, isFunction := decl.(*ast.FuncDecl)
			owner := isFunction && fn.Recv == nil && fn.Name.Name == "ProvisionOptsFromLease" && path == "executor/provision_opts.go"
			if owner {
				declarations++
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				constructed := false
				switch node := node.(type) {
				case *ast.CompositeLit:
					constructed = directProvisionOptsType(node.Type)
				case *ast.CallExpr:
					constructed = directProvisionOptsType(node.Fun)
					if name, ok := node.Fun.(*ast.Ident); ok && name.Name == "new" && len(node.Args) == 1 {
						constructed = directProvisionOptsType(node.Args[0])
					}
				}
				if constructed {
					constructors++
					if !owner {
						problems = append(problems, fmt.Sprintf("%s: ProvisionOpts constructor outside ProvisionOptsFromLease", fset.Position(node.Pos())))
					}
				}
				return true
			})
		}
	}
	if declarations != 1 {
		problems = append(problems, fmt.Sprintf("projection declarations = %d want 1", declarations))
	}
	if constructors != 1 {
		problems = append(problems, fmt.Sprintf("direct ProvisionOpts constructors = %d want 1", constructors))
	}
	return problems
}

func directProvisionOptsType(node ast.Expr) bool {
	switch node := node.(type) {
	case *ast.Ident:
		return node.Name == "ProvisionOpts"
	case *ast.SelectorExpr:
		return node.Sel.Name == "ProvisionOpts"
	case *ast.ParenExpr:
		return directProvisionOptsType(node.X)
	}
	return false
}
