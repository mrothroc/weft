package maintenance

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// The runtime owner must validate on both sides of directory creation. Current
// alone covers invalid existing roots but cannot certify creation of an absent root.
func TestM0JournalCreationUsesRuntimeRootOwner(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source location unavailable")
	}
	source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(filename), "cohort_host.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ensure, create token.Pos
	for _, declaration := range source.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "hostRegistry" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
				if owner, ok := selector.X.(*ast.Ident); ok && owner.Name == "runtimepath" && selector.Sel.Name == "EnsureRoot" {
					ensure = call.Pos()
				}
			}
			if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "NewRegistry" {
				create = call.Pos()
			}
			return true
		})
	}
	if ensure == token.NoPos || create == token.NoPos || ensure >= create {
		t.Fatal("journal creation bypasses runtimepath.EnsureRoot before NewRegistry")
	}
}

func TestM0JournalCreationValidatesRuntimeRoot(t *testing.T) {
	for _, shape := range []string{"permissions", "symlinked-child"} {
		t.Run(shape, func(t *testing.T) {
			root := runtimeenv.SetRuntimeRoot(t)
			if shape == "permissions" {
				if err := os.Chmod(root, 0755); err != nil {
					t.Fatal(err)
				}
			} else {
				layout, err := runtimepath.Current()
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), layout.Workers()); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := StartHost(t.Context(), t.TempDir(), "request")
			if err == nil {
				t.Fatal("invalid explicit runtime admitted journal creation")
			}
			if _, err := os.Lstat(filepath.Join(root, "maintenance")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refusal created journal: %v", err)
			}
		})
	}
}

func TestM0JournalCreationInitializesAbsentRuntimeRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtime")
	t.Setenv(runtimepath.Env, root)
	_, finish, err := StartHost(t.Context(), t.TempDir(), "request")
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(layout.Root)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("runtime creation did not preserve private mode: %v %v", info, err)
	}
}
