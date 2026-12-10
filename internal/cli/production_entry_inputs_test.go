package cli

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// These source controls complement the two-invocation behavioral tests and the
// existing daemon/MCP/worker/child behavior suites. Removing explicit forwarding
// must fail even if that entry's ambient HOME happens to match the supplied one.
func assertEntryInputCall(t *testing.T, path, entry, called, argument string) {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source location missing")
	}
	filename := filepath.Join(filepath.Dir(source), "../..", path)
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, filename, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != entry || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch f := call.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				name = f.Sel.Name
			}
			if name != called {
				return true
			}
			if argument == "" {
				found = true
				return true
			}
			for _, arg := range call.Args {
				var text bytes.Buffer
				if err := format.Node(&text, fs, arg); err != nil {
					t.Fatal(err)
				}
				if text.String() == argument {
					found = true
				}
			}
			return true
		})
	}
	if !found {
		t.Fatalf("production entry lost input composition: %s %s -> %s(%s)", path, entry, called, argument)
	}
}
func TestMCPEntryUsesInvocationInputs(t *testing.T) {
	assertEntryInputCall(t, "internal/cli/root.go", "runMCP", "RunWithOwnershipAwareTools", "i.inputs.Paths")
	assertEntryInputCall(t, "internal/mcp/server.go", "RunWithOwnershipAwareTools", "runMCPServer", "supplied")
	assertEntryInputCall(t, "internal/mcp/server.go", "runMCPServer", "StartHost", "supplied")
	assertEntryInputCall(t, "internal/cli/root.go", "runMCP", "NewWithContext", "i.inputs")
}
func TestDaemonEntryUsesInvocationInputs(t *testing.T) {
	assertEntryInputCall(t, "internal/cli/daemon_runtime.go", "defaultDaemonRunner", "StartHost", "inputs")
	assertEntryInputCall(t, "internal/cli/daemon_runtime.go", "prepareSchedulerRuntime", "loadDaemonSchedulerPlugins", "inputs")
	assertEntryInputCall(t, "internal/cli/daemon_runtime.go", "loadDaemonSchedulerPlugins", "StartHost", "inputs")
	assertEntryInputCall(t, "internal/cli/runtime_inputs.go", "bind", "runSchedulerStart", "i.inputs.Paths")
	assertEntryInputCall(t, "internal/cli/adhoc_enroll.go", "runAdhocEnroll", "maintenanceCommandScope", "inputs")
	assertEntryInputCall(t, "internal/cli/daemon_scheduler.go", "runPreparedScheduler", "DaemonRunner", "prepared.inputs.paths")
	assertEntryInputCall(t, "internal/cli/daemon_runtime.go", "defaultDaemonRunner", "ResolveDaemonBindings", "inputs")
}
func TestWorkerEntryUsesInvocationInputs(t *testing.T) {
	assertEntryInputCall(t, "internal/cli/runtime_inputs.go", "bind", "runWorkerStart", "i.inputs")
	assertEntryInputCall(t, "internal/cli/worker_start.go", "runWorkerStart", "runWorkerStartDetached", "inputs")
	assertEntryInputCall(t, "internal/cli/worker_start.go", "runWorkerStart", "runWorkerStartForeground", "inputs.Paths")
	assertEntryInputCall(t, "internal/cli/worker_start.go", "runWorkerStart", "runHeadlessWorkerChild", "inputs.Paths")
	assertEntryInputCall(t, "internal/cli/worker_start.go", "runWorkerStartDetached", "PrepareHostStart", "inputs.Paths")
	assertEntryInputCall(t, "internal/cli/worker_start.go", "runWorkerStartDetached", "spawnHeadlessWorker", "inputs")
	assertEntryInputCall(t, "internal/cli/worker_start.go", "runHeadlessWorkerChild", "StartHostChild", "inputs")
	// Worker mode is private to the command pipeline; every production command
	// enters Execute. Its deferred credential/workspace owners stay untouched.
	assertEntryInputCall(t, "internal/cli/root.go", "Execute", "newInvocation", "")
	assertEntryInputCall(t, "internal/cli/root.go", "execute", "bind", "rootCmd")
	assertEntryInputCall(t, "internal/cli/runtime_inputs.go", "newInvocation", "CaptureProcess", "")
}
func TestCollectorEntryPreservesInvocationEnvironment(t *testing.T) {
	assertEntryInputCall(t, "internal/cli/root.go", "Execute", "newInvocation", "")
	assertEntryInputCall(t, "internal/cli/root.go", "execute", "workerCollectorInvocation", "")
}
func TestPluginCommandEntryUsesInvocationInputs(t *testing.T) {
	assertEntryInputCall(t, "cmd/weft-local/main.go", "runWithTrace", "newChildInvocation", "")
	assertEntryInputCall(t, "cmd/weft-local/main.go", "runWithTrace", "WithRuntimeInputs", "i.inputs.Paths")
	assertEntryInputCall(t, "cmd/weft-local/main.go", "newChildInvocation", "CaptureProcess", "")
}

func TestCommandStartupEntryUsesInvocationInputs(t *testing.T) {
	assertEntryInputCall(t, "internal/cli/root.go", "initApp", "initializeApp", "inputs")
	assertEntryInputCall(t, "internal/cli/root.go", "initializeApp", "NewWithContext", "inputs")
	assertEntryInputCall(t, "internal/cli/runtime_inputs.go", "bind", "initApp", "i.inputs")
	assertEntryInputCall(t, "internal/cli/root.go", "execute", "registerStartupPluginCommands", "i.inputs")
	assertEntryInputCall(t, "internal/cli/runtime_inputs.go", "bind", "runGate", "i.inputs")
	assertEntryInputCall(t, "internal/cli/gate.go", "runGate", "initApp", "inputs")
	assertEntryInputCall(t, "internal/cli/auth_exec.go", "issueExecutionCredential", "LookupEnv", "\"WEFT_API_KEY\"")
}

// Exercise the same bind-before-gate order as Execute, plus a subsequent
// invocation on a tree whose capability gate is already installed.
func TestProductionEntryCapabilityGateBinding(t *testing.T) {
	t.Chdir(t.TempDir())
	// If binding accidentally replaces the gate, dry-run returns immediately;
	// a regression must fail this assertion rather than starting a producer.
	dry := schedulerStartCmd.Flags().Lookup("dry-run")
	oldDry, oldChanged := dry.Value.String(), dry.Changed
	if err := schedulerStartCmd.Flags().Set("dry-run", "true"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dry.Value.Set(oldDry); dry.Changed = oldChanged })
	all := map[string]bool{"daemon:worker-lifecycle": true, "daemon:worker-fleet": true, "daemon:worker-operator": true, "daemon:scheduler-frontier": true}
	oldStart, oldStatus, oldParent := schedulerStartCmd.Hidden, schedulerStatusCmd.Hidden, schedulerCmd.Hidden
	t.Cleanup(func() {
		applyClusterCapabilityGates(rootCmd, all)
		schedulerStartCmd.Hidden, schedulerStatusCmd.Hidden, schedulerCmd.Hidden = oldStart, oldStatus, oldParent
		rootCmd.SetArgs(nil)
	})
	for _, preGated := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh-Execute-order", true: "already-gated-tree"}[preGated], func(t *testing.T) {
			applyClusterCapabilityGates(rootCmd, all)
			if preGated {
				applyClusterCapabilityGates(rootCmd, map[string]bool{})
			}
			restore := newInvocation().bind(rootCmd)
			defer restore()
			restoreContexts := preserveCommandContexts(rootCmd)
			defer restoreContexts()
			if !preGated {
				applyClusterCapabilityGates(rootCmd, map[string]bool{})
			}
			err := execThroughCobra(rootCmd, "scheduler", "start")
			if err == nil || !strings.Contains(err.Error(), "does not advertise daemon:scheduler-frontier") {
				t.Fatalf("binding pre-empted capability refusal: %v", err)
			}
		})
	}
}

func TestProductionEntryCapabilityGateOrdering(t *testing.T) {
	raw, err := os.ReadFile("root.go")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), "root.go", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	var bind, gate, dispatch token.Pos
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "execute" || fn.Recv == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "applyClusterCapabilityGates" {
				gate = call.Pos()
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok {
					if id.Name == "i" && sel.Sel.Name == "bind" {
						bind = call.Pos()
					}
					if id.Name == "rootCmd" && (sel.Sel.Name == "Execute" || sel.Sel.Name == "ExecuteC") {
						// The version fast path also executes Cobra before gates.
						// Only the final dispatch can satisfy the ordering check.
						dispatch = max(dispatch, call.Pos())
					}
				}
			}
			return true
		})
	}
	if bind == 0 || gate <= bind || dispatch <= gate {
		t.Fatal("Execute must bind inputs, then install capability gates, then dispatch")
	}
}
