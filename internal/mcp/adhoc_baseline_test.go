package mcp_test

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// This controlled adapter only records ingress. It cannot start a subprocess or
// write the caller's source checkout; execution itself is the forbidden effect.
type adhocIngressProbe struct{ executions int }

func (p *adhocIngressProbe) Execute(_ context.Context, _ string, q *executor.Quest) (<-chan executor.Event, error) {
	p.executions++
	events := make(chan executor.Event, 1)
	events <- executor.CompleteEvent{Action: executor.ActionComplete, TaskID: q.Task.ID}
	close(events)
	return events, nil
}

func adhocProbeRegistry(t *testing.T) (*executor.ExecutorRegistry, *adhocIngressProbe) {
	t.Helper()
	p := &adhocIngressProbe{}
	r := executor.NewExecutorRegistry()
	r.RegisterAdapter("ingress-probe", func(executor.ExecutorConfig) (executor.Executor, error) { return p, nil })
	if err := r.LoadFromConfig([]executor.ExecutorConfig{{Name: "fixture-engine", Adapter: "ingress-probe", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	return r, p
}

func TestAdhocCorePromptBaseline(t *testing.T) {
	root, adhoc, _ := managedAdhocFixture(t)
	queue := &mockEnqueuer{}
	// No TaskCreator, hydration, task policy or SDLC provider is installed.
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{
		ProjectRoot: root, Adhoc: adhoc, Enqueuer: queue, LocalEnqueuer: queue,
	})
	result := callDaemonTool(t, tool, map[string]any{
		"action": "enqueue", "placement": "adhoc", "prompt": "inspect fixture", "executor": "fixture-engine", "force": true,
	})
	if result.IsError {
		t.Fatalf("taskless placement=adhoc must not require TaskCreator/project_id or pool admission: %s", daemonResultText(t, result))
	}
	if queue.lastReq.TaskID != "" {
		t.Fatalf("taskless ad hoc dispatched a pool task %q", queue.lastReq.TaskID)
	}
}

func TestAdhocPlacementDoesNotCreateTask(t *testing.T) {
	root, adhoc, _ := managedAdhocFixture(t)
	creator := newTestTaskCreator()
	queue := &mockEnqueuer{}
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{
		ProjectRoot: root, Adhoc: adhoc, TaskCreator: creator, Enqueuer: queue, LocalEnqueuer: queue,
	})
	result := callDaemonTool(t, tool, map[string]any{
		"action": "enqueue", "placement": "adhoc", "prompt": "inspect fixture", "executor": "fixture-engine",
		"project_id": "fixture-project", "force": true,
	})
	if result.IsError {
		t.Fatal(daemonResultText(t, result))
	}
	if got := creator.counter.Load(); got != 0 {
		t.Errorf("placement=adhoc created %d persistent task(s); want zero", got)
	}
	if queue.lastReq.TaskID != "" {
		t.Errorf("placement=adhoc submitted pool task %q instead of calling RunOnce", queue.lastReq.TaskID)
	}
	var outcome struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &outcome); err != nil {
		t.Fatal(err)
	}
	if outcome.Status == "enqueued" {
		t.Error("placement=adhoc returned pool acceptance rather than an invocation outcome")
	}
}

func TestPoolPromptPlacementCharacterization(t *testing.T) {
	reg, _ := adhocProbeRegistry(t)
	creator := newTestTaskCreator()
	queue := &mockEnqueuer{}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
		ProjectRoot: t.TempDir(), TaskCreator: creator, Enqueuer: queue, LocalEnqueuer: queue,
	})
	result := callDaemonTool(t, tool, map[string]any{
		"action": "enqueue", "prompt": "inspect fixture", "executor": "fixture-engine", "project_id": "fixture-project", "force": true,
	})
	if result.IsError {
		t.Fatal(daemonResultText(t, result))
	}
	if creator.counter.Load() != 1 || queue.lastReq.TaskID == "" || queue.lastReq.Run.Placement != "pool" || queue.lastReq.Run.RunID == "" {
		t.Fatalf("omitted placement must preserve task creation and admitted pool identity: creates=%d request=%+v", creator.counter.Load(), queue.lastReq)
	}
}
