package adhoclease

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

const quiescenceCallerFile = "internal/daemon/maintenance/m0inventory/adhoc.go"

func checkQuiescenceCallers(sources map[string][]byte) error {
	count := 0
	for name, body := range sources {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, body, 0)
		if err != nil {
			return err
		}
		var violation error
		ast.Inspect(file, func(node ast.Node) bool {
			match := false
			switch value := node.(type) {
			case *ast.SelectorExpr:
				match = value.Sel.Name == "WithMaintenanceQuiescence"
			case *ast.Ident:
				if value.Name == "WithMaintenanceQuiescence" && value.Obj != nil && value.Obj.Kind == ast.Fun {
					decl, _ := value.Obj.Decl.(*ast.FuncDecl)
					match = decl != nil && value != decl.Name
				}
			}
			if !match {
				return true
			}
			count++
			allowed := false
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && fn.Body.Pos() <= node.Pos() && node.End() <= fn.Body.End() {
					allowed = name == quiescenceCallerFile && fn.Name.Name == "withNativeQuiescence" && fn.Recv == nil
				}
			}
			if !allowed {
				violation = fmt.Errorf("%s: unapproved native observation caller", fset.Position(node.Pos()))
			}
			return false
		})
		if violation != nil {
			return violation
		}
	}
	if count != 1 {
		return fmt.Errorf("native observation has %d production callers, require one", count)
	}
	return nil
}
func TestMaintenanceQuiescenceSingleProductionCaller(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if root == parent {
			t.Fatal("root not found")
		}
		root = parent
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
	err = fs.WalkDir(directory.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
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
	if err := checkQuiescenceCallers(sources); err != nil {
		t.Fatal(err)
	}
}
func TestMaintenanceQuiescenceCallerGuardControls(t *testing.T) {
	good := []byte(`package m0inventory;func withNativeQuiescence(){adhoclease.WithMaintenanceQuiescence()}`)
	if err := checkQuiescenceCallers(map[string][]byte{quiescenceCallerFile: good}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`package worker;func wrong(){adhoclease.WithMaintenanceQuiescence()}`, `package worker;var invoke=adhoclease.WithMaintenanceQuiescence`, `package adhoclease;func wrong(){WithMaintenanceQuiescence()};func WithMaintenanceQuiescence(){}`} {
		if err := checkQuiescenceCallers(map[string][]byte{quiescenceCallerFile: good, "internal/worker/foreign.go": []byte(bad)}); err == nil {
			t.Fatal("foreign caller admitted")
		}
	}
	if err := checkQuiescenceCallers(map[string][]byte{}); err == nil {
		t.Fatal("missing caller admitted")
	}
}
