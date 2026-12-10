package adhoclease_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func witnessExportCallers(sources map[string][]byte) error {
	count := 0
	for name, body := range sources {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, body, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		var finding error
		ast.Inspect(file, func(n ast.Node) bool {
			selector, ok := n.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "ExportMaintenanceWitness" {
				return true
			}
			function := ""
			for _, d := range file.Decls {
				if f, ok := d.(*ast.FuncDecl); ok && f.Body != nil && f.Body.Pos() <= selector.Pos() && selector.End() <= f.Body.End() {
					function = f.Name.Name
				}
			}
			count++
			if name != "internal/daemon/maintenance/m0inventory/adhoc.go" || function != "withNativeQuiescence" {
				finding = fmt.Errorf("%s: unapproved witness export caller", fset.Position(selector.Pos()))
			}
			return true
		})
		if finding != nil {
			return finding
		}
	}
	if count != 1 {
		return fmt.Errorf("witness export has %d production references, want one", count)
	}
	return nil
}

func TestM0WitnessExportSingleCaller(t *testing.T) {
	root, err := os.OpenRoot("../../..")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if _, err = root.Stat("go.work"); err != nil {
		t.Fatal(err)
	}
	sources := map[string][]byte{}
	err = fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if e.IsDir() {
			if name != "." && (strings.HasPrefix(e.Name(), ".") || e.Name() == "vendor" || e.Name() == "testdata" || e.Name() == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, err := root.ReadFile(name)
		if err == nil {
			sources[name] = data
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = witnessExportCallers(sources); err != nil {
		t.Fatal(err)
	}
	good := map[string][]byte{"internal/daemon/maintenance/m0inventory/adhoc.go": []byte(`package m0inventory;import a "wefthq.dev/weft/internal/daemon/adhoclease";func withNativeQuiescence(x a.MaintenanceQuiescence){x.ExportMaintenanceWitness(nil)}`)}
	if err = witnessExportCallers(good); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`package bad;import a "wefthq.dev/weft/internal/daemon/adhoclease";func second(x a.MaintenanceQuiescence){x.ExportMaintenanceWitness(nil)}`,
		`package bad;import a "wefthq.dev/weft/internal/daemon/adhoclease";type O=a.MaintenanceQuiescence;func second(x O){alias:=x;ref:=alias.ExportMaintenanceWitness;_ = ref}`,
		`package bad;import . "wefthq.dev/weft/internal/daemon/adhoclease";var ref=MaintenanceQuiescence.ExportMaintenanceWitness`,
	} {
		good["plugins/weft-local/pluginserver/unapproved.go"] = []byte(body)
		if err = witnessExportCallers(good); err == nil || !strings.Contains(err.Error(), "unapproved witness export caller") {
			t.Fatal("witness caller pin missed reference", err)
		}
	}
	delete(good, "plugins/weft-local/pluginserver/unapproved.go")
	delete(good, "internal/daemon/maintenance/m0inventory/adhoc.go")
	if err = witnessExportCallers(good); err == nil {
		t.Fatal("stale witness caller pin accepted")
	}
}
