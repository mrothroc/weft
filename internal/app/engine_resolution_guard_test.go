package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type resolutionEdge struct{ file, function, callee string }

// This closed source corpus proves ownership/delegation at the dispatch seams,
// not arbitrary Go equivalence. Physical registry retrieval is not name policy.
var resolutionEdges = []resolutionEdge{
	{"core/executor/execution_timeout.go", "EffectiveExecutionTimeout", "ResolveExecutionTimeout"},
	{"internal/daemon/dispatch/service.go", "executorExecutionTimeout", "ResolveExecutionTimeout"},
	{"internal/executor/registry.go", "List", "inventoryMemberLocked"},
	{"internal/executor/registry.go", "Available", "inventoryMemberLocked"},
	{"internal/executor/registry.go", "atCapacityLocked", "inventoryMemberLocked"},
	{"internal/executor/registry.go", "CapacityNotify", "inventoryMemberLocked"},
	{"internal/executor/registry.go", "FirstAvailable", "inventoryMemberLocked"},
	{"internal/daemon/executor_catalog.go", "LoadExecutorCatalog", "SetInventoryNames"},
	{"internal/daemon/dispatch/dispatch.go", "PrepareDispatch", "prepareDispatch"},
	{"internal/daemon/dispatch/dispatch.go", "prepareDispatch", "ResolveRegistryEngine"},
	{"internal/daemon/dispatch/enqueue.go", "PrepareEnqueue", "prepareEnqueue"},
	{"internal/daemon/dispatch/enqueue.go", "prepareEnqueue", "ResolveRegistryEngine"},
	{"internal/daemon/dispatch/queue.go", "SubmitTask", "ResolveRegistryEngine"},
	{"internal/daemon/dispatch/queue.go", "ResolveRegistryEngine", "InventoryNames"},
	{"internal/daemon/dispatch/queue.go", "ResolveRegistryEngine", "RegisteredNames"},
	{"internal/daemon/dispatch/queue.go", "ResolveRegistryEngine", "ResolveLocalEngine"},
	{"internal/app/daemon_bindings.go", "ResolveDaemonBindings", "WithExecutorInventory"},

	{"internal/app/app_executors.go", "buildExecutorRegistry", "LoadExecutorCatalog"},
	{"internal/app/app_executors.go", "buildDispatchConfigSource", "ExecutionDefaults"},
	{"internal/cli/daemon_engine.go", "buildWorkerRegistry", "LoadExecutorCatalog"},
	{"internal/cli/daemon_engine.go", "executorConfigsFromDaemonConfig", "ExecutorConfigs"},
	{"internal/daemon/executor_catalog.go", "ExecutorConfigs", "executorCatalog"},
	{"internal/daemon/config.go", "ExecutionDefaults", "executorCatalog"},
	{"internal/daemon/executor_catalog.go", "LoadExecutorCatalog", "executorCatalog"},
	{"core/worker/workflow_execution.go", "resolvedStageSettings", "ResolveExecution"},
	{"internal/executor/registry.go", "Get", "resolveExecutionLocked"},
	{"internal/executor/registry.go", "Create", "resolveExecutionLocked"},
	{"internal/executor/registry_resolution.go", "resolveExecutionLocked", "ResolveExecution"},
	{"internal/daemon/runcomposition/engine.go", "EngineFactoryFromRegistry", "Get"},
	{"internal/daemon/runcomposition/engine.go", "EngineFactoryFromRegistry", "Create"},
	{"internal/daemon/runcomposition/engine.go", "EngineFactoryFromRegistry", "CreateForExecution"},
	{"internal/daemon/dispatch/queue.go", "ResolveLocalEngine", "ResolveExecution"},
	{"internal/daemon/dispatch/queue.go", "ResolveLocalEngine", "EmptyLocalEngineError"},
}

func resolutionCorpus(t *testing.T) map[string][]byte {
	t.Helper()
	corpus := map[string][]byte{}
	for _, dir := range []string{"internal/app", "internal/mcp", "internal/cli", "internal/daemon", "internal/daemon/dispatch", "internal/daemon/runcomposition", "internal/executor", "core/worker", "core/executor"} {
		files, err := filepath.Glob(filepath.Join("..", "..", dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			corpus[filepath.ToSlash(filepath.Join(dir, filepath.Base(file)))] = data
		}
	}
	return corpus
}

func resolutionViolations(corpus map[string][]byte) []string {
	problems := enqueuerPolicyViolations(corpus)
	seen := map[resolutionEdge]bool{}
	owners := 0
	attachments := 0
	strictDeclaredLoad := false
	for path, data := range corpus {
		file, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if fn.Name.Name == "attachAdmission" {
				attachments++
			}
			if fn.Name.Name == "ResolveExecution" {
				owners++
				if path != "core/executor/engine_resolution.go" {
					problems = append(problems, "extra resolver: "+path)
				}
			}
			timeoutLookups := map[*ast.IndexExpr]bool{}
			ast.Inspect(fn, func(node ast.Node) bool {
				// These two legacy timeout projections consume no engine recipe.
				if (path == "core/executor/execution_timeout.go" && fn.Name.Name == "EffectiveExecutionTimeout") ||
					(path == "internal/daemon/dispatch/service.go" && fn.Name.Name == "executorExecutionTimeout") {
					if field, ok := node.(*ast.SelectorExpr); ok && field.Sel.Name == "ExecutionTimeout" {
						if index, ok := field.X.(*ast.IndexExpr); ok {
							timeoutLookups[index] = true
						}
					}
				}
				if path == "internal/daemon/executor_catalog.go" && fn.Name.Name == "LoadExecutorCatalog" {
					if branch, ok := node.(*ast.IfStmt); ok {
						if assignment, ok := branch.Init.(*ast.AssignStmt); ok && len(assignment.Rhs) == 1 {
							if call, ok := assignment.Rhs[0].(*ast.CallExpr); ok {
								if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "LoadFromConfig" {
									ast.Inspect(branch.Body, func(n ast.Node) bool {
										if returned, ok := n.(*ast.ReturnStmt); ok && len(returned.Results) != 0 {
											strictDeclaredLoad = true
										}
										return true
									})
								}
							}
						}
					}
				}
				if call, ok := node.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						seen[resolutionEdge{path, fn.Name.Name, sel.Sel.Name}] = true
						if sel.Sel.Name == "DefaultExecutorConfigs" && path != "internal/daemon/executor_catalog.go" && !strings.Contains(path, "/builtins/") {
							problems = append(problems, "duplicate catalogue: "+path)
						}
						if (sel.Sel.Name == "LoadFromConfig" || sel.Sel.Name == "LoadFromConfigBestEffort") && (strings.HasPrefix(path, "internal/app/") || strings.HasPrefix(path, "internal/cli/")) {
							problems = append(problems, "registration bypasses catalogue loader: "+path)
						}
					}
					if id, ok := call.Fun.(*ast.Ident); ok {
						seen[resolutionEdge{path, fn.Name.Name, id.Name}] = true
					}
				}
				if index, ok := node.(*ast.IndexExpr); ok {
					if sel, ok := index.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "ExecutorDefaults" && path != "core/executor/engine_resolution.go" && !timeoutLookups[index] {
						problems = append(problems, "inline defaults lookup: "+path)
					}
				}
				return true
			})
		}
	}
	if attachments != 1 {
		problems = append(problems, "expected one attachAdmission owner")
	}
	if owners != 1 {
		problems = append(problems, "expected one core resolver owner")
	}
	if !strictDeclaredLoad {
		problems = append(problems, "declared profiles must return strict loading failures")
	}
	for _, edge := range resolutionEdges {
		if !seen[edge] {
			problems = append(problems, "missing delegation: "+edge.file+":"+edge.function+" -> "+edge.callee)
		}
	}
	return problems
}

func TestEngineResolutionOwnershipAtDispatchSeams(t *testing.T) {
	if problems := resolutionViolations(resolutionCorpus(t)); len(problems) != 0 {
		t.Fatal(problems)
	}
}

func TestEngineResolutionGuardMutations(t *testing.T) {
	if problems := resolutionViolations(resolutionCorpus(t)); len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, edge := range resolutionEdges {
		t.Run(edge.function+"-"+edge.callee, func(t *testing.T) {
			corpus := resolutionCorpus(t)
			// Only the private copy is modified; the real source remains read-only.
			before := string(corpus[edge.file])
			corpus[edge.file] = []byte(strings.ReplaceAll(before, edge.callee+"(", "bypassedResolution("))
			if string(corpus[edge.file]) == before {
				t.Fatal("mutation insertion did not change source")
			}
			want := "missing delegation: " + edge.file + ":" + edge.function + " -> " + edge.callee
			if problems := strings.Join(resolutionViolations(corpus), "\n"); !strings.Contains(problems, want) {
				t.Fatalf("guard accepted bypassed delegation: %s", problems)
			}
		})
	}
	for _, site := range []resolutionEdge{
		{"core/executor/execution_timeout.go", "EffectiveExecutionTimeout", ""},
		{"internal/daemon/dispatch/service.go", "executorExecutionTimeout", ""},
	} {
		corpus := resolutionCorpus(t)
		corpus[site.file] = append(corpus[site.file], []byte("\nfunc "+site.function+"() { _ = base.Contract.ExecutorDefaults[base.RequiredEngine].Model }\n")...)
		if !strings.Contains(strings.Join(resolutionViolations(corpus), "\n"), "inline defaults lookup: "+site.file) {
			t.Fatal("guard allowed engine lookup through timeout projection")
		}
	}
	corpus := resolutionCorpus(t)
	corpus["core/worker/hidden.go"] = []byte("package worker; func hidden(base lease) { _ = base.Contract.ExecutorDefaults[base.RequiredEngine] }")
	if len(resolutionViolations(corpus)) == 0 {
		t.Fatal("guard accepted defaults lookup hidden in helper")
	}
	corpus = resolutionCorpus(t)
	corpus["internal/app/hidden.go"] = []byte("package app; func hidden(r registry) { r.LoadFromConfigBestEffort(nil) }")
	if len(resolutionViolations(corpus)) == 0 {
		t.Fatal("guard accepted registration hidden in helper")
	}
	corpus = resolutionCorpus(t)
	file := "internal/daemon/executor_catalog.go"
	corpus[file] = []byte(strings.ReplaceAll(string(corpus[file]), "registry.LoadFromConfig(", "registry.LoadFromConfigBestEffort("))
	if len(resolutionViolations(corpus)) == 0 {
		t.Fatal("guard accepted best-effort declared loading")
	}
}

// This checks only the documented contract phrases, not arbitrary prose or the
// execution behavior proved by the composed regression tests.
func TestEngineResolutionDocsDescribeOverrideRefusal(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "architecture", "stage-execution-settings.md"))
	if err != nil {
		t.Fatal(err)
	}
	section := strings.Split(strings.Split(string(data), "## Engine resolution\n")[1], "## Placement\n")[0]
	for _, phrase := range []string{"entire same-name built-in execution recipe", "STAGE_ENGINE_UNAVAILABLE", "EXECUTOR_REQUIRED", "Worker startup", "ad hoc admission", "never silently restores"} {
		if !strings.Contains(section, phrase) {
			t.Errorf("engine-resolution section omits %q", phrase)
		}
	}
}
