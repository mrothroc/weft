package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestPoolSettingsAmbiguousBranchBeforeEngine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: entry
states:
 - {name: entry, executor_action: compose}
 - {name: inspect, executor_action: inspect, execution: {}}
 - {name: bypass, executor_action: compose}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [inspect, bypass]}
 - {from: inspect, to: [done]}
 - {from: bypass, to: [done]}
`
	// Without a settings contract the run is legacy: the reached reviewer stage
	// is refused at entry, after the earlier admitted work ran.
	returned := false
	engine := &artifactRunEngine{returned: &returned}
	backend := &wfMockBackend{}
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil)
	lease := executor.TaskLease{Run: executor.RunBinding{Placement: "pool"}, TaskID: "task", LeaseToken: "token", TaskSpec: json.RawMessage(`{"task":{}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: "entry", TargetState: "done"}}
	err := w.RunWorkflow(context.Background(), &lease)
	var refusal *executor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported || refusal.State != "inspect" || engine.calls != 1 {
		t.Fatalf("entry backstop: err=%v executions=%d", err, engine.calls)
	}
	if len(backend.completeCalls) != 0 {
		t.Fatal("completed unsupported reviewer stage")
	}
	// With the settings contract and run state the same branch executes.
	run := executor.RunBinding{RunID: "opaque-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
	engine = &artifactRunEngine{returned: &returned}
	backend = &wfMockBackend{}
	w = NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil)
	w.executionSettingsVersion = executor.ExecutionSettingsVersion
	state := &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
	w.runStates = state
	lease = executor.TaskLease{Run: run, TaskID: "task", ExecutionID: "executor", LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", TaskSpec: json.RawMessage(`{"task":{}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: "entry", TargetState: "done"}, Contract: executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
	if err = w.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatalf("supported pool settings branch refused: %v", err)
	}
	if engine.calls != 2 || len(backend.completeCalls) != 1 || len(state.s.StageVisits) != 2 || state.s.StageVisits[1].Stage != "inspect" {
		t.Fatalf("supported branch: executions=%d completes=%d visits=%+v", engine.calls, len(backend.completeCalls), state.s.StageVisits)
	}
}
