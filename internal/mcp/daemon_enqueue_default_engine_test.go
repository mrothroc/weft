package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// TestEnqueueLocalSingleExecutorResolvesDefault pins the operator ruling: on the
// LOCAL path with no executor argument, when exactly one executor is registered
// it becomes the required engine. The resolved engine must reach the queue row,
// the response, and (implicitly, via the row) the lease predicate that refuses
// empty-engine rows.
func TestEnqueueLocalSingleExecutorResolvesDefault(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	tool, localQueue := newQueueBackedDaemonTool(t, reg)

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something locally",
		"project_id": "test-project",
		"model":      "gpt-5",
	})

	if result.IsError {
		t.Fatalf("local enqueue with one registered executor and no executor arg = %s, want success", daemonResultText(t, result))
	}
	if localQueue.Count() != 1 {
		t.Fatalf("queued rows = %d, want 1", localQueue.Count())
	}
	spec := localQueue.specs[0]
	if spec.RequiredEngine != "test" {
		t.Errorf("row required engine = %q, want the single registered executor %q", spec.RequiredEngine, "test")
	}
	if spec.Contract.Model != "gpt-5" {
		t.Errorf("row contract model = %q, want the requested model %q", spec.Contract.Model, "gpt-5")
	}

	var resp struct {
		Executor string `json:"executor"`
		Queue    string `json:"queue"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &resp); err != nil {
		t.Fatalf("unmarshal enqueue response: %v", err)
	}
	if resp.Executor != "test" {
		t.Errorf("response executor = %q, want the resolved engine %q", resp.Executor, "test")
	}
	if resp.Queue != "local" {
		t.Errorf("response queue = %q, want %q", resp.Queue, "local")
	}
}

// TestEnqueueLocalExplicitExecutorStillWins pins that resolution does not change
// an explicit choice: a named engine is used verbatim, even when it is not the
// only registered one.
func TestEnqueueLocalExplicitExecutorStillWins(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test", Adapter: "test"},
		{Name: "other", Adapter: "test"},
	})
	tool, localQueue := newQueueBackedDaemonTool(t, reg)

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do something locally",
		"project_id": "test-project",
		"executor":   "other",
	})

	if result.IsError {
		t.Fatalf("local enqueue with an explicit executor = %s, want success", daemonResultText(t, result))
	}
	if localQueue.Count() != 1 {
		t.Fatalf("queued rows = %d, want 1", localQueue.Count())
	}
	if got := localQueue.specs[0].RequiredEngine; got != "other" {
		t.Errorf("row required engine = %q, want the explicit %q", got, "other")
	}
}

// TestLocalEnqueuerResolvesSingleRegisteredEngine pins the submit-time half of
// the rule: even when the handler fast-path is bypassed, SubmitTask resolves a
// single registered executor rather than refusing, so the backend never receives
// an empty engine.
func TestLocalEnqueuerResolvesSingleRegisteredEngine(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	localQueue := &enqueueTestLocalQueue{}
	le := mcp.NewLocalEnqueuer(reg, localQueue)

	err := le.SubmitTask(context.Background(), mcp.EnqueueRequest{
		TaskID:         "task-default-engine",
		TaskSpec:       []byte(`{}`),
		RequiredEngine: "",
		Contract:       daemonproto.EnqueueContract{ExecutionTimeout: "15m", RevisionBudget: 1, WorkspaceMode: "worktree"},
	})
	if err != nil {
		t.Fatalf("SubmitTask with an empty engine and one registered executor = %v, want it resolved", err)
	}
	if len(localQueue.specs) != 1 {
		t.Fatalf("backend Enqueue calls = %d, want 1", len(localQueue.specs))
	}
	if got := localQueue.specs[0].RequiredEngine; got != "test" {
		t.Errorf("resolved required engine = %q, want %q", got, "test")
	}
}

// TestLocalEnqueuerRefusesEmptyWithNoRegisteredEngine pins that resolution has a
// floor: with nothing registered there is nothing to resolve to, so the empty
// engine is still refused and never stored.
func TestLocalEnqueuerRefusesEmptyWithNoRegisteredEngine(t *testing.T) {
	reg := newTestRegistry(t, nil)
	localQueue := &enqueueTestLocalQueue{}
	le := mcp.NewLocalEnqueuer(reg, localQueue)

	err := le.SubmitTask(context.Background(), mcp.EnqueueRequest{
		TaskID:         "task-no-engine",
		TaskSpec:       []byte(`{}`),
		RequiredEngine: "",
		Contract:       daemonproto.EnqueueContract{ExecutionTimeout: "15m", RevisionBudget: 1, WorkspaceMode: "worktree"},
	})
	if err == nil {
		t.Fatal("SubmitTask with an empty engine and no registered executors returned nil; want a refusal")
	}
	if !strings.Contains(err.Error(), "no local executors are registered") {
		t.Errorf("error = %q, want it to say no local executors are registered", err)
	}
	if len(localQueue.specs) != 0 {
		t.Errorf("backend Enqueue was reached (%+v); a refused row must not be written", localQueue.specs)
	}
}
