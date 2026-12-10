package worker

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"testing"
)

// This source guard covers only the two lease-to-provision call sites below.
// Recording-provisioner tests separately check the values they actually send.
func TestRunnerProvisionCallsUseSharedBuilder(t *testing.T) {
	for _, site := range []struct {
		name, file, receiver, method, provision, builder string
	}{
		{"runtime", "../executor/runtime.go", "RunnerRuntime", "Run", "r.provisioner.Provision", "ProvisionOptsFromLease(r.lease)"},
		{"workflow", "workflow.go", "WorkflowRunner", "runWorkflow", "w.provisioner.Provision", "executor.ProvisionOptsFromLease(*lease)"},
	} {
		t.Run(site.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, site.file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			render := func(node ast.Node) string {
				var out bytes.Buffer
				if err := format.Node(&out, fset, node); err != nil {
					t.Fatal(err)
				}
				return out.String()
			}
			methods, calls := 0, 0
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != site.method || fn.Recv == nil || render(fn.Recv.List[0].Type) != "*"+site.receiver {
					continue
				}
				methods++
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok || render(call.Fun) != site.provision {
						return true
					}
					calls++
					if len(call.Args) != 2 || render(call.Args[1]) != site.builder {
						t.Errorf("%s opts argument must be %s", site.provision, site.builder)
					}
					return true
				})
			}
			if methods != 1 || calls != 1 {
				t.Errorf("matched methods=%d provisioning calls=%d, want one each", methods, calls)
			}
		})
	}
}
