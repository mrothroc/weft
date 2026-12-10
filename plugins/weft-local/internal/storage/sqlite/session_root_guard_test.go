package sqlite

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// Session provenance uses root admission, while lease_root metadata still
// authenticates the exact acquisition root. Keep those comparisons distinct.
func sessionRootSourceGuard(sources map[string]string) error {
	sites := map[string]string{"BindWorkSessionExecution": "LeaseRootAdmits", "CloseWorkSessionExecution": "LeaseRootAdmits", "checkedSavedGrant": "LeaseRootAdmits", "leaseRootAdmission": "LeaseRootAdmissionSQL"}
	owners := map[string]int{"LeaseRootAdmits": 0, "LeaseRootAdmissionSQL": 0}
	seen := map[string]bool{}
	for path, source := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), path, source, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if _, ok := owners[fn.Name.Name]; ok {
				owners[fn.Name.Name]++
			}
			want, ok := sites[fn.Name.Name]
			if !ok {
				continue
			}
			calls, local := 0, false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "storage" && sel.Sel.Name == want {
							calls++
						}
					}
				}
				if binary, ok := node.(*ast.BinaryExpr); ok && (binary.Op == token.EQL || binary.Op == token.NEQ) {
					for _, side := range []ast.Expr{binary.X, binary.Y} {
						if sel, ok := side.(*ast.SelectorExpr); ok && sel.Sel.Name == "RepoRoot" {
							local = true
						}
						if id, ok := side.(*ast.Ident); ok && id.Name == "root" {
							local = true
						}
					}
				}
				return true
			})
			if calls != 1 || local {
				return fmt.Errorf("session root admission site %s has direct root comparison or lacks one shared call", fn.Name.Name)
			}
			seen[fn.Name.Name] = true
		}
	}
	for name := range sites {
		if !seen[name] {
			return fmt.Errorf("missing shared session root consumer %s", name)
		}
	}
	for name, count := range owners {
		if count != 1 {
			return fmt.Errorf("root policy owner %s: got %d definitions, want one", name, count)
		}
	}
	return nil
}

func TestSessionRootAdmissionSingleOwner(t *testing.T) {
	sources := map[string]string{}
	for _, path := range []string{"../../service/work_sessions_binding.go", "queue_resume.go", "queue_authority.go", "../lease_root.go"} {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		sources[path] = string(data)
	}
	if err := sessionRootSourceGuard(sources); err != nil {
		t.Fatal(err)
	}
	for _, site := range []struct{ path, call, comparison string }{
		{"../../service/work_sessions_binding.go", "!storage.LeaseRootAdmits(leaseRoot, scope)", "ws.RepoRoot != root"},
		{"../../service/work_sessions_binding.go", "!storage.LeaseRootAdmits(leaseScope, scope)", "ws.RepoRoot != binding.Root"},
		{"queue_resume.go", "!storage.LeaseRootAdmits(l.queueRoot, storage.QueueSessionRoot(l.queueRoot, root))", "root != l.projectRoot"},
		{"queue_authority.go", "return storage.LeaseRootAdmissionSQL(root)", "if root == \"\" { return \"\", nil }; return \"project_root=?\", []any{root}"},
	} {
		clone := make(map[string]string, len(sources))
		for path, source := range sources {
			clone[path] = source
		}
		if strings.Count(clone[site.path], site.call) != 1 {
			t.Fatal("root guard positive control missed known consumer")
		}
		clone[site.path] = strings.Replace(clone[site.path], site.call, site.comparison, 1)
		if err := sessionRootSourceGuard(clone); err == nil {
			t.Fatalf("root guard missed direct comparison at %s", site.call)
		}
	}
}
