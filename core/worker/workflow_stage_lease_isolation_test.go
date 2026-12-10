package worker

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// stageLeaseEngine records the settings each stage invocation received.
type stageLeaseEngine struct {
	seen []executor.TaskLease
}

func (e *stageLeaseEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.seen = append(e.seen, lease)
	return gate.StageOutput{Data: "ok"}, nil
}

// ADR 0022 section 2: a stage's engine, model and options reach the engine
// through a per-invocation value. The lease the caller holds keeps what was
// leased, whatever the stages selected.
func TestStageSettingsLeaveCallerLeaseUnchanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: draft
states:
 - {name: draft, executor_action: compose, execution: {engine: alpha, model: alpha-model, options: {effort: high}}}
 - {name: inspect, executor_action: inspect, execution: {engine: beta, model: beta-model, options: {effort: low}}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: draft, to: [inspect]}
 - {from: inspect, to: [done]}
`
	run := executor.RunBinding{RunID: "opaque-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "adhoc", Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
	leasedOptions := map[string]string{"effort": "leased"}
	lease := &executor.TaskLease{
		Run: run, TaskID: "task", ExecutionID: "executor", LeaseToken: "token", LeaseGeneration: "generation",
		RequiredEngine: "leased", TaskSpec: json.RawMessage(`{"task":{}}`),
		Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: "draft", TargetState: "done"},
		Contract: executor.TaskContract{
			ExecutionSettingsVersion: executor.ExecutionSettingsVersion,
			Model:                    "leased-model",
			ExecutorOptions:          leasedOptions,
			ExecutorDefaults: executor.ExecutionSettingsSnapshot{
				"leased": {Adapter: "fixture"}, "alpha": {Adapter: "fixture"}, "beta": {Adapter: "fixture"},
			},
		},
	}
	engine := &stageLeaseEngine{}
	var created []string
	backend := &wfMockBackend{}
	w := NewWorkflowRunner(backend, func(name string) (executor.RuntimeEngine, error) {
		created = append(created, name)
		return engine, nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, nil)
	w.executionSettingsVersion = executor.ExecutionSettingsVersion
	w.runStates = &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}

	if err := w.RunWorkflow(context.Background(), lease); err != nil {
		t.Fatalf("run: %v", err)
	}

	// Positive control: both stages ran, each with its own settings.
	if len(engine.seen) != 2 || len(created) != 2 || created[0] != "alpha" || created[1] != "beta" {
		t.Fatalf("stages did not select their engines: created=%v invocations=%d", created, len(engine.seen))
	}
	for i, want := range []struct{ engine, model, effort string }{{"alpha", "alpha-model", "high"}, {"beta", "beta-model", "low"}} {
		got := engine.seen[i]
		if got.StageExecution == nil || got.StageExecution.Engine != want.engine || got.StageExecution.Model != want.model || got.StageExecution.Options["effort"] != want.effort {
			t.Fatalf("stage %d invocation settings = %+v, want %+v", i, got.StageExecution, want)
		}
	}

	if lease.RequiredEngine != "leased" {
		t.Errorf("caller lease RequiredEngine = %q, want the leased value", lease.RequiredEngine)
	}
	if lease.Contract.Model != "leased-model" {
		t.Errorf("caller lease Contract.Model = %q, want the leased value", lease.Contract.Model)
	}
	if !maps.Equal(lease.Contract.ExecutorOptions, map[string]string{"effort": "leased"}) || !maps.Equal(leasedOptions, map[string]string{"effort": "leased"}) {
		t.Errorf("caller lease Contract.ExecutorOptions = %v (shared map %v), want the leased value", lease.Contract.ExecutorOptions, leasedOptions)
	}
	if lease.StageExecution != nil {
		t.Errorf("caller lease StageExecution = %+v, want nil", lease.StageExecution)
	}
}

// Source guard: in this package only applyStageSettings assigns a lease's
// engine, model, executor options or stage execution, and only resolveStage
// calls it. A new assignment elsewhere would write stage settings somewhere
// the per-stage lease value does not cover.
func TestStageSettingsAssignedOnlyThroughStageLease(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	guarded := func(expr ast.Expr) string {
		sel, ok := expr.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		switch sel.Sel.Name {
		case "RequiredEngine", "StageExecution":
			return sel.Sel.Name
		case "Model", "ExecutorOptions":
			if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "Contract" {
				return "Contract." + sel.Sel.Name
			}
		}
		return ""
	}
	assigned := map[string]bool{}
	var callers []string
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.AssignStmt:
					for _, lhs := range node.Lhs {
						field := guarded(lhs)
						if field == "" {
							continue
						}
						if fn.Name.Name != "applyStageSettings" {
							t.Errorf("%s: %s assigns lease field %s outside applyStageSettings", fset.Position(node.Pos()), fn.Name.Name, field)
						}
						assigned[field] = true
					}
				case *ast.CallExpr:
					if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "applyStageSettings" {
						callers = append(callers, fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	// A guard that matched nothing proves nothing.
	for _, field := range []string{"RequiredEngine", "Contract.Model", "Contract.ExecutorOptions", "StageExecution"} {
		if !assigned[field] {
			t.Errorf("guard found no assignment of %s; it no longer observes stage settings", field)
		}
	}
	if len(callers) != 1 || callers[0] != "resolveStage" {
		t.Errorf("applyStageSettings callers = %v, want only resolveStage", callers)
	}
}
