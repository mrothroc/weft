package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// This checks receiver-local calls and engine writes, including closures and
// receiver helpers. It does not follow arbitrary free-function data flow.
func enqueuerPolicyViolations(corpus map[string][]byte) []string {
	var problems []string
	files := map[string]*ast.File{}
	receivers := map[string]bool{}
	for path, data := range corpus {
		file, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		files[path] = file
		for _, imp := range file.Imports {
			name, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasSuffix(name, "/codextest") || strings.HasSuffix(name, "/nativecapture") {
				problems = append(problems, "test-support import: "+path)
			}
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "SubmitTask" {
				receivers[file.Name.Name+"."+resolutionReceiver(fn)] = true
			}
		}
	}
	for _, required := range []string{"dispatch.LocalEnqueuer", "mcp.ProtocolEnqueuer", "app.guardedDaemonEnqueuer"} {
		if !receivers[required] {
			problems = append(problems, "missing enqueuer census: "+required)
		}
	}
	for _, path := range []string{"internal/daemon/dispatch/queue.go", "internal/mcp/daemon_component_clients.go", "internal/app/app_executors.go", "internal/app/daemon_binding_guards.go"} {
		if files[path] == nil {
			problems = append(problems, "missing policy source: "+path)
		}
	}
	for path, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			receiver := file.Name.Name + "." + resolutionReceiver(fn)
			if fn.Name.Name == "ValidateExplicitEngine" {
				problems = append(problems, "enqueuer policy: "+path+":"+receiver)
			}
			if !receivers[receiver] {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					name := resolutionCallName(call)
					switch name {
					case "RegisteredNames", "InventoryNames", "ResolveLocalEngine", "ResolveExecution", "ValidateExplicitEngine":
						problems = append(problems, "enqueuer policy: "+path+":"+receiver+" -> "+name)
					case "ResolveRegistryEngine":
						if receiver != "dispatch.LocalEnqueuer" || fn.Name.Name != "SubmitTask" {
							problems = append(problems, "enqueuer policy: "+path+":"+receiver)
						}
					}
				}
				if assign, ok := node.(*ast.AssignStmt); ok {
					for _, lhs := range assign.Lhs {
						field, ok := lhs.(*ast.SelectorExpr)
						if !ok || field.Sel.Name != "RequiredEngine" {
							continue
						}
						// The direct local adapter may only project the common helper's result.
						if receiver != "dispatch.LocalEnqueuer" || fn.Name.Name != "SubmitTask" || len(assign.Rhs) != 1 || !resolutionIdent(assign.Rhs[0], "engine") {
							problems = append(problems, "enqueuer engine rewrite: "+path+":"+receiver)
						}
					}
				}
				return true
			})
		}
	}
	return problems
}
func resolutionReceiver(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return ""
	}
	expr := fn.Recv.List[0].Type
	if ptr, ok := expr.(*ast.StarExpr); ok {
		expr = ptr.X
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
func resolutionCallName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}
func resolutionIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

func TestEnqueuerPolicyGuardMutations(t *testing.T) {
	baseline := resolutionCorpus(t)
	if problems := enqueuerPolicyViolations(baseline); len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, tc := range []struct{ name, path, source, want string }{
		{"protocol-validator", "internal/mcp/daemon_component_clients.go", `func (e *ProtocolEnqueuer) ValidateExplicitEngine(requiredEngine string) error { if requiredEngine == "" || e == nil || e.availableExecutors == nil { return nil }; _, err := dispatch.ResolveLocalEngine(requiredEngine, e.availableExecutors()); return err }`, "enqueuer policy:"},
		{"inline-default", "internal/mcp/daemon_component_clients.go", `func (e *ProtocolEnqueuer) choose(req EnqueueRequest) { names := []string{"fixture"}; if req.RequiredEngine == "" { req.RequiredEngine = names[0] } }`, "enqueuer engine rewrite:"},
		{"receiver-population", "internal/app/daemon_binding_guards.go", `func (e *guardedDaemonEnqueuer) choose(registry *executor.ExecutorRegistry, name string) []string { if name == "" { return registry.InventoryNames() }; return registry.RegisteredNames() }`, "enqueuer policy:"},
		{"test-support", "internal/app/forbidden_support.go", "package app\nimport _ \"wefthq.dev/weft/internal/executor/codex/codextest\"", "test-support import:"},
		{"neutral-test-support", "internal/app/forbidden_support.go", "package app\nimport _ \"wefthq.dev/weft/internal/testutil/nativecapture\"", "test-support import:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			corpus := resolutionCorpus(t)
			before := string(corpus[tc.path])
			corpus[tc.path] = append(corpus[tc.path], []byte("\n"+tc.source+"\n")...)
			if string(corpus[tc.path]) == before {
				t.Fatal("mutation insertion did not change source")
			}
			if _, err := parser.ParseFile(token.NewFileSet(), tc.path, corpus[tc.path], 0); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(enqueuerPolicyViolations(corpus), "\n"); !strings.Contains(got, tc.want) {
				t.Fatalf("guard accepted mutation %s: %s", tc.name, got)
			}
		})
	}
	for _, mode := range []string{"empty", "missing-mcp", "missing-source", "no-methods"} {
		t.Run(mode, func(t *testing.T) {
			corpus := resolutionCorpus(t)
			switch mode {
			case "empty":
				corpus = map[string][]byte{}
			case "missing-mcp":
				for path := range corpus {
					if strings.HasPrefix(path, "internal/mcp/") {
						delete(corpus, path)
					}
				}
			case "missing-source":
				delete(corpus, "internal/app/app_executors.go")
			case "no-methods":
				for path, data := range corpus {
					corpus[path] = []byte(strings.ReplaceAll(string(data), "SubmitTask(", "NotEnqueue("))
				}
			}
			if got := strings.Join(enqueuerPolicyViolations(corpus), "\n"); !strings.Contains(got, "missing ") {
				t.Fatalf("guard accepted mutation %s: %s", mode, got)
			}
		})
	}
}
