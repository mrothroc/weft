package admissionstore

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

const maintenanceInventoryCallerFile = "internal/daemon/dispatch/admissionstore/maintenance_inventory.go"

func checkMaintenanceExportCallers(sources map[string][]byte) error {
	count := 0
	for name, body := range sources {
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, body, 0)
		if err != nil {
			return err
		}

		var invalid error
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "ExportForMaintenance" {
				return true
			}
			count++
			var function *ast.FuncDecl
			for _, decl := range file.Decls {
				candidate, ok := decl.(*ast.FuncDecl)
				if ok && candidate.Body != nil && candidate.Body.Pos() <= selector.Pos() && selector.End() <= candidate.Body.End() {
					function = candidate
					break
				}
			}
			approved := name == maintenanceInventoryCallerFile && function != nil && function.Name.Name == "CaptureMaintenanceInventory" && function.Recv != nil && len(function.Recv.List) == 1
			receiver, receiverOK := selector.X.(*ast.Ident)
			if approved {
				pointer, pointerOK := function.Recv.List[0].Type.(*ast.StarExpr)
				var store *ast.Ident
				if pointerOK {
					store, _ = pointer.X.(*ast.Ident)
				}
				names := function.Recv.List[0].Names
				approved = receiverOK && pointerOK && store != nil && store.Name == "Store" && len(names) == 1 && names[0].Name == receiver.Name
			}
			if !approved {
				invalid = fmt.Errorf("%s: unapproved maintenance export reference", set.Position(selector.Pos()))
			}
			return true
		})
		if invalid != nil {
			return invalid
		}

	}
	if count != 1 {
		return fmt.Errorf("maintenance export has %d production references; require exactly one", count)
	}
	return nil
}

func TestAdmissionMaintenanceExportSingleProductionCaller(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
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
		raw, err := directory.ReadFile(name)
		if err != nil {
			return err
		}
		sources[filepath.ToSlash(name)] = raw
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkMaintenanceExportCallers(sources); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionMaintenanceExportCallerGuardControls(t *testing.T) {
	approved := []byte(`package admissionstore;func(s *Store)CaptureMaintenanceInventory(){s.ExportForMaintenance(nil)}`)
	if err := checkMaintenanceExportCallers(map[string][]byte{maintenanceInventoryCallerFile: approved}); err != nil {
		t.Fatal(err)
	}
	// A method value is a caller too; moving invocation into a closure is no escape.
	for _, body := range []string{
		`package worker;func outside(s *Store){s.ExportForMaintenance(nil)}`,
		`package worker;func outside(s *Store){invoke:=s.ExportForMaintenance;_ = invoke}`,
		`package worker;var invoke=(*Store).ExportForMaintenance`,
	} {
		sources := map[string][]byte{maintenanceInventoryCallerFile: approved, "internal/daemon/worker/foreign.go": []byte(body)}
		if err := checkMaintenanceExportCallers(sources); err == nil {
			t.Fatal("foreign export caller escaped the structural guard")
		}
	}
	if err := checkMaintenanceExportCallers(map[string][]byte{}); err == nil {
		t.Fatal("missing inventory caller accepted")
	}
}
