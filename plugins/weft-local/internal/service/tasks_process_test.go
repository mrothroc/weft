package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type recordingTransitionOrchestrator struct {
	calls    int
	decision *TransitionDecision
	err      error
}

func (o *recordingTransitionOrchestrator) RequestTransition(_ context.Context, _ *model.Task, _ string) (*TransitionDecision, error) {
	o.calls++
	return o.decision, o.err
}

func TestCheckTransition_ResolvedProcessStillConsultsOrchestrator(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, err := store.CreateProject(ctx, model.CreateProject{
		Name:        "Gated project",
		ProcessName: "gated",
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	resolver, err := process.NewProcessResolver(ctx, root, process.NewProcessProviderFromMap(map[string][]byte{
		"gated": []byte(`
process:
  name: gated
  version: "1.0"
  description: test process
states:
  - name: todo
  - name: completed
    terminal: true
    terminal_kind: success
initial: todo
transitions:
  - from: todo
    to: [completed]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
hints: {}
params:
  claim_timeout: 30m
  max_attempts: 1
  poison_task_escalation: false
`),
	}))
	if err != nil {
		t.Fatalf("create process resolver: %v", err)
	}

	orch := &recordingTransitionOrchestrator{
		decision: &TransitionDecision{Allow: false, Reason: "quality gate rejected"},
	}
	svc := NewTaskService(DepsFromFullStore(store), WithProcessResolver(resolver), WithOrchestrator(orch))
	task := &model.Task{ID: "task-1", ProjectID: project.ID, Status: model.TaskStatusTodo}

	err = svc.CheckTransition(ctx, task, model.TaskStatusCompleted)
	if err == nil {
		t.Fatal("CheckTransition = nil, want orchestrator denial")
	}
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "quality gate rejected") {
		t.Fatalf("CheckTransition error = %v, want gate denial wrapping ErrInvalid", err)
	}
	if orch.calls != 1 {
		t.Fatalf("orchestrator calls = %d, want 1", orch.calls)
	}
}

func TestCheckTransition_ProcessResolutionErrorFailsClosed(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, err := store.CreateProject(ctx, model.CreateProject{
		Name:        "Unknown process project",
		ProcessName: "missing-process",
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	resolver, err := process.NewProcessResolver(ctx, root, nil)
	if err != nil {
		t.Fatalf("create process resolver: %v", err)
	}
	orch := &recordingTransitionOrchestrator{decision: &TransitionDecision{Allow: true}}
	svc := NewTaskService(DepsFromFullStore(store), WithProcessResolver(resolver), WithOrchestrator(orch))
	task := &model.Task{ID: "task-2", ProjectID: project.ID, Status: model.TaskStatusTodo}

	err = svc.CheckTransition(ctx, task, model.TaskStatusClaimed)
	if err == nil || !strings.Contains(err.Error(), `unknown process "missing-process"`) {
		t.Fatalf("CheckTransition error = %v, want process resolution failure", err)
	}
	if orch.calls != 0 {
		t.Fatalf("orchestrator calls = %d, want 0 after resolution failure", orch.calls)
	}
}
