package executor

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Generic containment helpers serve other policies. This guard targets the
// combined source/common exclusion, including renamed containment helpers.
func managedLocationSourceGuard(sources map[string]string) error {
	definitions, rules := 0, 0
	for name, source := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if fn.Name.Name == "ValidateManagedWorktreeLocation" {
				definitions++
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				binary, ok := node.(*ast.BinaryExpr)
				if !ok || binary.Op != token.LOR {
					return true
				}
				calls := map[string]int{}
				ast.Inspect(binary, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok || len(call.Args) < 2 {
						return true
					}
					callee, ok := call.Fun.(*ast.Ident)
					if !ok {
						return true
					}
					ast.Inspect(call.Args[0], func(node ast.Node) bool {
						if ident, ok := node.(*ast.Ident); ok {
							name := strings.ToLower(ident.Name)
							if strings.Contains(name, "source") {
								calls[callee.Name] |= 1
							}
							if strings.Contains(name, "common") {
								calls[callee.Name] |= 2
							}
						}
						return true
					})
					return true
				})
				for _, scope := range calls {
					if scope == 3 {
						rules++
						if name != "core/executor/workspace_worktree_location.go" || fn.Name.Name != "ValidateManagedWorktreeLocation" {
							err = fmt.Errorf("second source/common containment rule in %s (%s)", name, fn.Name.Name)
						}
						break
					}
				}
				return false
			})
			if err != nil {
				return err
			}
		}
	}
	if definitions != 1 || rules != 1 {
		return fmt.Errorf("expected one managed location definition and source/common rule, got %d definitions and %d rules", definitions, rules)
	}
	return nil
}

func TestManagedWorktreeLocationSingleRule(t *testing.T) {
	root := filepath.Join("..", "..")
	reader, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	sources := map[string]string{}
	for _, dir := range []string{"core", "internal", "plugins"} {
		if err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			file, err := reader.Open(name)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			body, err := io.ReadAll(file)
			if err != nil {
				return err
			}
			sources[filepath.ToSlash(name)] = string(body)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := managedLocationSourceGuard(sources); err != nil {
		t.Fatal(err)
	}
}

func TestManagedWorktreeLocationGuardRejectsSecondCopy(t *testing.T) {
	sources := map[string]string{
		"core/executor/workspace_worktree_location.go": `package executor
func ValidateManagedWorktreeLocation(source, common, location string) error {
 if pathInsideWorktree(source, location) || pathInsideWorktree(common, location) { return nil }; return nil
}`,
		"plugins/example/duplicate.go": `package example
func duplicate(source, common, location string) bool {
 return renamedInside(source, location) || renamedInside(common, location)
}`,
	}
	if err := managedLocationSourceGuard(sources); err == nil || !strings.Contains(err.Error(), "second source/common containment rule") {
		t.Fatalf("guard missed duplicate: %v", err)
	}
}
