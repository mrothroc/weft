package pluginserver

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func bindingProductionAST(t *testing.T) map[string]*ast.File {
	t.Helper()
	files := map[string]*ast.File{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = parsed
	}
	return files
}
func bindingWorkerMethod(fn *ast.FuncDecl) bool {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	ptr, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	name, ok := ptr.X.(*ast.Ident)
	return ok && name.Name == "daemonWorkerBackend"
}
func TestWorkerBinding_HandlerStructure(t *testing.T) {
	t.Parallel()
	found := false
	for file, parsed := range bindingProductionAST(t) {
		for _, decl := range parsed.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				for _, spec := range gen.Specs {
					if typ, ok := spec.(*ast.TypeSpec); ok && typ.Name.Name == "workerBinding" {
						found = true
					}
				}
			}
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !bindingWorkerMethod(fn) {
				continue
			}
			admissions := 0
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if selector.Sel.Name == "beginWorkerRequest" {
					admissions++
				}
				switch selector.Sel.Name {
				case "ownerID", "ownerTaskSvc", "ownerLeaser", "ownerReporter":
					t.Errorf("%s:%s calls forbidden owner accessor %s", file, fn.Name.Name, selector.Sel.Name)
				}
				return true
			})
			if strings.HasPrefix(fn.Name.Name, "handle") && fn.Name.Name != "handleRegister" && fn.Name.Name != "handleLiveness" && admissions != 1 {
				t.Errorf("%s:%s must enter one ordinary request admission, got %d", file, fn.Name.Name, admissions)
			}
		}
	}
	if !found {
		t.Fatal("workerBinding type missing")
	}
}
func TestWorkerBinding_BindOwnerProductionCallers(t *testing.T) {
	t.Parallel()
	calls := 0
	for file, parsed := range bindingProductionAST(t) {
		for _, decl := range parsed.Decls {
			name, allowed := "package initializer", false
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
				allowed = bindingWorkerMethod(fn) && name == "handleRegister"
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok || (selector.Sel.Name != "bindOwner" && selector.Sel.Name != "bindOwnerLocked") {
					return true
				}
				if !allowed {
					t.Errorf("%s:%s is an unauthorized binder caller/reference", file, name)
				}
				calls++
				return true
			})
		}
	}
	if calls != 1 {
		t.Fatalf("binder references=%d, want one worker_register caller", calls)
	}
}
func TestWorkerBinding_AdmissionStructure(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("bridge_daemon_worker_binding.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(raw)
	if strings.Contains(source, "registrationGate.Lock()") {
		t.Fatal("blocking registration writer can starve new requests")
	}
	for _, required := range []string{"registrationGate.TryLock()", "b.binding != old", "b.requestRevision != revision", "b.requestsInFlight != 0", "preparation.Err() != nil"} {
		if !strings.Contains(source, required) {
			t.Errorf("admission guard missing %s", required)
		}
	}
	start := strings.Index(source, "if !b.registrationGate.TryLock()")
	if start < 0 {
		t.Fatal("TryLock admission missing")
	}
	end := strings.Index(source[start:], "admitted, done := b.beginWorkerRequest(ctx)")
	if end < 0 {
		t.Fatal("exclusive admission section missing")
	}
	exclusive := source[start : start+end]
	for _, forbidden := range []string{"ListQueueRows(", "CheckLeaseRef(", "constructBinding(", "registrationAdvisory(", ".close()"} {
		if strings.Contains(exclusive, forbidden) {
			t.Errorf("exclusive admission does I/O: %s", forbidden)
		}
	}
}
