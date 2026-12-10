package sqliteguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func maintenanceBeginReferences(sources map[string][]byte) error {
	approved := map[string]string{"BeginMaintenanceSession": "o", "BeginReservedMaintenanceSession": "r"}
	seen := map[string]int{}
	for name, body := range sources {
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, body, 0)
		if err != nil {
			return err
		}
		var finding error
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "BeginSession" {
				return true
			}
			function := ""
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if ok && fn.Body != nil && fn.Body.Pos() <= selector.Pos() && selector.End() <= fn.Body.End() {
					function = fn.Name.Name
					break
				}
			}
			receiver, ok := selector.X.(*ast.Ident)
			if name != "internal/sqliteguard/maintenance_preflight.go" || !ok || approved[function] == "" || receiver.Name != approved[function] {
				finding = fmt.Errorf("%s: session Begin reference bypasses public preflight", set.Position(selector.Pos()))
			}
			seen[function]++
			return true
		})
		if finding != nil {
			return finding
		}
	}
	for function := range approved {
		if seen[function] != 1 {
			return fmt.Errorf("%s has %d lower Begin references, want 1", function, seen[function])
		}
	}
	return nil
}
func TestM0SessionBeginRequiresPublicPreflight(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err = os.Stat(filepath.Join(root, "go.work")); err == nil {
			break
		}
		next := filepath.Dir(root)
		if next == root {
			t.Fatal("repository root not found")
		}
		root = next
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	}()
	sources := map[string][]byte{}
	err = fs.WalkDir(directory.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if name != "." && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "vendor" || entry.Name() == "node_modules" || entry.Name() == "testdata") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		body, err := directory.ReadFile(name)
		if err != nil {
			return err
		}
		sources[filepath.ToSlash(name)] = body
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := maintenanceBeginReferences(sources); err != nil {
		t.Fatal(err)
	}
}
func TestM0SessionBeginCallerPinControls(t *testing.T) {
	good := []byte(`package sqliteguard;func(o *Owner)BeginMaintenanceSession(){o.BeginSession()};func(o *Owner)BeginReservedMaintenanceSession(){r.BeginSession()}`)
	sources := map[string][]byte{"internal/sqliteguard/maintenance_preflight.go": good}
	if err := maintenanceBeginReferences(sources); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`package outside;func bypass(){owner.BeginSession()}`,
		`package outside;func bypass(){begin:=owner.BeginSession;begin()}`,
		`package outside;import alias "wefthq.dev/weft/internal/sqliteguard";var begin=(*alias.Owner).BeginSession`,
		`package outside;import . "wefthq.dev/weft/internal/sqliteguard";var begin=(*Reservation).BeginSession`,
	} {
		sources["outside/caller.go"] = []byte(body)
		if err := maintenanceBeginReferences(sources); err == nil {
			t.Fatal("unapproved direct or aliased reference accepted", body)
		}
	}
}
