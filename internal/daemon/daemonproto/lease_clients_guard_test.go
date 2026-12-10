package daemonproto

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func leaseClientViolations(name string, source []byte) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		return []string{err.Error()}
	}
	aliases := map[string]bool{}
	for _, i := range f.Imports {
		p, _ := strconv.Unquote(i.Path.Value)
		if p != "wefthq.dev/weft/internal/daemon/daemonproto" && p != "wefthq.dev/weft/core/plugin/daemonproto" {
			continue
		}
		alias := "daemonproto"
		if i.Name != nil {
			alias = i.Name.Name
		}
		aliases[alias] = true
	}
	requests := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.TypeSpec)
		if !ok {
			return true
		}
		if sel, ok := spec.Type.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && aliases[id.Name] && (sel.Sel.Name == "WorkerLeaseParams" || sel.Sel.Name == "WorkerResolveRunBindingParams") {
				requests[spec.Name.Name] = true
			}
		}
		return true
	})
	var issues []string
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			id, ok := s.X.(*ast.Ident)
			if ok && aliases[id.Name] && (s.Sel.Name == "DecodeWorkerLease" || s.Sel.Name == "DecodeWorkerResolveRunBindingResult") {
				issues = append(issues, name+": unselected lease decoder")
			}
		}
		c, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		isRequest := false
		if sel, ok := c.Type.(*ast.SelectorExpr); ok {
			id, ok := sel.X.(*ast.Ident)
			isRequest = ok && aliases[id.Name] && (sel.Sel.Name == "WorkerLeaseParams" || sel.Sel.Name == "WorkerResolveRunBindingParams")
		}
		if id, ok := c.Type.(*ast.Ident); ok {
			isRequest = requests[id.Name] || aliases["."] && (id.Name == "WorkerLeaseParams" || id.Name == "WorkerResolveRunBindingParams")
		}
		if !isRequest {
			return true
		}
		members := map[string]bool{}
		for _, v := range c.Elts {
			if kv, ok := v.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok {
					members[k.Name] = true
				}
			}
		}
		if !members["ProcessDrainVersion"] || !members["ProcessHost"] {
			issues = append(issues, name+": missing process recovery selection")
		}
		return true
	})
	return issues
}

func TestLeaseClientSelectionInventory(t *testing.T) {
	// Deliberate old-peer probes live in _test.go files. No non-test client is exempt.
	root, err := os.OpenRoot(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, dir := range []string{"test/e2e", "internal/testutil"} {
		err := fs.WalkDir(root.FS(), dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			source, err := root.ReadFile(path)
			if err != nil {
				return err
			}
			for _, issue := range leaseClientViolations(path, source) {
				t.Error(issue)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
func TestLeaseClientSelectionInventoryRejectsDrift(t *testing.T) {
	aliased := []byte("package fixture\nimport h \"wefthq.dev/weft/core/plugin/daemonproto\"\ntype params = h.WorkerLeaseParams\nfunc client(){ _ = params{RunContractVersion:1} }")
	if len(leaseClientViolations("alias.go", aliased)) != 1 {
		t.Fatal("inventory missed aliased lease request")
	}
	for _, body := range []string{`_ = p.WorkerLeaseParams{RunContractVersion:1}`, `_ = h.WorkerResolveRunBindingParams{ExecutionID:"id"}`, `_ = p.DecodeWorkerLease`, `_ = h.DecodeWorkerResolveRunBindingResult`} {
		source := []byte("package fixture\nimport h \"wefthq.dev/weft/internal/daemon/daemonproto\"\nimport p \"wefthq.dev/weft/core/plugin/daemonproto\"\nfunc client(){" + body + "}")
		if len(leaseClientViolations("fixture.go", source)) != 1 {
			t.Fatal("inventory missed lease client drift", body)
		}
	}
	source := []byte("package fixture\nimport h \"wefthq.dev/weft/core/plugin/daemonproto\"\nfunc client(){_ = h.WorkerLeaseParams{ProcessDrainVersion:1,ProcessHost:host}}")
	if issues := leaseClientViolations("fixture.go", source); len(issues) != 0 {
		t.Fatal(issues)
	}
}
