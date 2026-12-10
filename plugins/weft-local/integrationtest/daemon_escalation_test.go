package integrationtest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"errors"
	_ "modernc.org/sqlite"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	pluginmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDaemonStatusIncludesEscalationCount(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "fast", Adapter: "test", MaxConcurrent: 1},
	})
	escStore, err := escalation.NewStore(filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatalf("creating escalation store: %v", err)
	}
	t.Cleanup(func() { _ = escStore.Close() })
	tool := mcp.NewWorkerToolWithDeps(reg, mcp.DaemonToolDeps{
		EscalationProvider: escStore,
	}, nil)

	_, err = escStore.CreateEscalation(context.Background(), &escalation.Escalation{
		TaskID:   "task-esc-1",
		Question: "Which path should we take?",
		Options:  []string{"A", "B"},
	})
	if err != nil {
		t.Fatalf("creating escalation: %v", err)
	}

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "registry"})
	if result.IsError {
		t.Fatalf("status returned error: %s", daemonResultText(t, result))
	}

	var status struct {
		EscalatedTasks    int    `json:"escalated_tasks"`
		EscalationMessage string `json:"escalation_message"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &status); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if status.EscalatedTasks != 1 {
		t.Fatalf("escalated_tasks = %d, want 1", status.EscalatedTasks)
	}
	// The hint names the canonical core read (worker escalations), not the
	// daemon compatibility action that stays callable until its retirement.
	if !strings.Contains(status.EscalationMessage, "worker action=escalations") {
		t.Fatalf("escalation_message = %q, want mention of worker action=escalations", status.EscalationMessage)
	}
}

func TestDaemonListEscalations(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "fast", Adapter: "test", MaxConcurrent: 1},
	})
	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "project.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating project store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store

	projectSvc := pluginservice.NewProjectService(hostStore)
	taskSvc := pluginservice.NewTaskService(pluginservice.DepsFromFullStore(hostStore))
	project, err := projectSvc.Create(context.Background(), pluginmodel.CreateProject{Name: "Daemon Escalations"})
	if err != nil {
		t.Fatalf("creating project: %v", err)
	}
	task, err := taskSvc.Create(context.Background(), pluginmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "Escalated task title",
		Status:    "todo",
	})
	if err != nil {
		t.Fatalf("creating task: %v", err)
	}

	escStore, err := escalation.NewStore(filepath.Join(tmpDir, "daemon.db"))
	if err != nil {
		t.Fatalf("creating escalation store: %v", err)
	}
	t.Cleanup(func() { _ = escStore.Close() })
	dispatchDeps := mcp.DispatchDeps{Lifecycle: newTestDispatchLifecycle(taskSvc)}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
		DispatchDeps:       &dispatchDeps,
		EscalationProvider: escStore,
	})

	_, err = escStore.CreateEscalation(context.Background(), &escalation.Escalation{
		TaskID:       task.ID,
		Question:     "Budget exhausted",
		ExecutorName: "claude",
		Options:      []string{"reassign to codex", "investigate manually"},
		Metadata: map[string]string{
			"model":         "gpt-5.2",
			"gate_name":     "code_review",
			"attempt_count": "4",
		},
	})
	if err != nil {
		t.Fatalf("creating escalation: %v", err)
	}

	result := callDaemonTool(t, tool, map[string]any{"action": "list_escalations"})
	if result.IsError {
		t.Fatalf("list_escalations returned error: %s", daemonResultText(t, result))
	}

	var parsed struct {
		Escalations []struct {
			TaskID       string `json:"task_id"`
			Title        string `json:"title"`
			ExecutorName string `json:"executor_name"`
			Model        string `json:"model"`
			GateName     string `json:"gate_name"`
			AttemptCount int    `json:"attempt_count"`
		} `json:"escalations"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.Count != 1 || len(parsed.Escalations) != 1 {
		t.Fatalf("count=%d len=%d, want 1", parsed.Count, len(parsed.Escalations))
	}
	got := parsed.Escalations[0]
	if got.TaskID != task.ID {
		t.Fatalf("task_id = %q, want %q", got.TaskID, task.ID)
	}
	if got.Title != "Escalated task title" {
		t.Fatalf("title = %q, want %q", got.Title, "Escalated task title")
	}
	if got.Model != "gpt-5.2" || got.GateName != "code_review" || got.AttemptCount != 4 {
		t.Fatalf("unexpected escalation context: %+v", got)
	}
}

func TestDaemonRedispatch(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "codex", Adapter: "test", MaxConcurrent: 1},
	})

	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "project.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating project store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store
	writeRedispatchOwnerWorkflow(t, tmpDir)

	project, err := hostStore.CreateProject(context.Background(), pluginmodel.CreateProject{
		Name:        "Redispatch Project",
		ProcessName: "widget-delivery",
	})
	if err != nil {
		t.Fatalf("creating project: %v", err)
	}
	task, err := store.CreateTask(context.Background(), pluginmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "Redispatch escalated task",
		Status:    string(pluginmodel.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("creating task: %v", err)
	}

	taskService := pluginservice.NewTaskService(pluginservice.DepsFromFullStore(hostStore), pluginservice.WithProjectStore(hostStore))
	escalated := pluginmodel.TaskStatusEscalated
	if _, err := taskService.TransitionTask(context.Background(), task.ID, pluginservice.TaskTransitionCommand{Status: escalated, Reason: "", Force: true}); err != nil {
		t.Fatalf("setting escalated status: %v", err)
	}

	escStore, err := receiptEscalationStore(t, tmpDir)
	if err != nil {
		t.Fatalf("creating escalation store: %v", err)
	}
	t.Cleanup(func() { _ = escStore.Close() })

	created, err := escStore.CreateEscalation(context.Background(), &escalation.Escalation{
		TaskID:       task.ID,
		Question:     "Design review budget exhausted",
		ExecutorName: "codex",
		Metadata: map[string]string{
			"workflow_state":   "escalated",
			"model":            "gpt-4.1-mini",
			"gate_name":        "design_review",
			"attempt_count":    "3",
			"workspace_uri":    "gs://bucket/tenant/task/workspace.tar.gz",
			"workspace_sha256": "deadbeef",
		},
	})
	if err != nil {
		t.Fatalf("creating escalation: %v", err)
	}

	enqueuer := &mockEnqueuer{}
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "ignored",
		},
	}

	dispatchDeps := mcp.DispatchDeps{
		Lifecycle: newTestDispatchLifecycle(taskService),
		Hydrator: &mockHydrator{
			title: "Redispatch escalated task",
		},
	}
	// ADR 0015: the host no longer copies the escalation's workflow_state onto
	// the lease itself — it FORWARDS status and recorded_state to the active
	// plugin and writes back the answer. This stub stands in for that plugin at
	// the host seam so this test keeps asserting what it is about: that
	// redispatch preserves the workspace contract, engine, model and re-entry
	// state together. The arms that prove the host forwards rather than applies
	// are in internal/mcp/daemon_redispatch_startstate_test.go; that the plugin
	// ranks recorded_state first is proven in
	// plugins/weft-local/pluginserver/bridge_workflow_start_state_test.go; and
	// the real stdio roundtrip is
	// internal/plugin/integration/workflow_start_state_roundtrip_test.go.
	tool := newReceiptFixtureTool(t, reg, mcp.DaemonToolDeps{
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		WorkspaceUploader:          uploader,
		ConsumerLiveness:           liveConsumer(),
		ProjectRoot:                tmpDir,
		DispatchDeps:               &dispatchDeps,
		ProcessResolver:            newTestProcessResolver(t),
		EscalationProvider:         escStore,
		WorkflowStartStateResolver: recordedStateResolver{},
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "redispatch",
		"task_id": task.ID,
		"model":   "gpt-5.2",
	})
	if result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}

	if uploader.called {
		t.Fatal("workspace uploader should not be called during redispatch")
	}
	if enqueuer.lastReq.TaskID != task.ID {
		t.Fatalf("TaskID = %q, want %q", enqueuer.lastReq.TaskID, task.ID)
	}
	if enqueuer.lastReq.Contract.WorkspaceMode != "tarball" {
		t.Fatalf("WorkspaceMode = %q, want tarball", enqueuer.lastReq.Contract.WorkspaceMode)
	}
	if enqueuer.lastReq.Contract.WorkspaceURI != "gs://bucket/tenant/task/workspace.tar.gz" {
		t.Fatalf("WorkspaceURI = %q", enqueuer.lastReq.Contract.WorkspaceURI)
	}
	if enqueuer.lastReq.Contract.WorkspaceSHA256 != "deadbeef" {
		t.Fatalf("WorkspaceSHA256 = %q, want deadbeef", enqueuer.lastReq.Contract.WorkspaceSHA256)
	}
	if enqueuer.lastReq.Contract.Model != "gpt-5.2" {
		t.Fatalf("Model = %q, want gpt-5.2", enqueuer.lastReq.Contract.Model)
	}
	if enqueuer.lastReq.RequiredEngine != "codex" {
		t.Fatalf("RequiredEngine = %q, want codex", enqueuer.lastReq.RequiredEngine)
	}
	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected workflow to be attached")
	}
	if enqueuer.lastReq.Workflow.ProcessName != "widget-delivery" {
		t.Fatalf("ProcessName = %q, want widget-delivery", enqueuer.lastReq.Workflow.ProcessName)
	}
	if enqueuer.lastReq.Workflow.StartState != "escalated" {
		t.Fatalf("StartState = %q, want escalated", enqueuer.lastReq.Workflow.StartState)
	}
	if enqueuer.lastReq.Workflow.TargetState != "completed" {
		t.Fatalf("TargetState = %q, want completed", enqueuer.lastReq.Workflow.TargetState)
	}

	current, err := taskService.Get(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("loading task after redispatch: %v", err)
	}
	if current.Status != pluginmodel.TaskStatusInProgress {
		t.Fatalf("task status = %q, want in_progress", current.Status)
	}

	pending, err := escStore.ListPendingEscalations(context.Background())
	if err != nil {
		t.Fatalf("listing pending escalations: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending escalations = %d, want 0", len(pending))
	}

	var parsed struct {
		TaskID          string `json:"task_id"`
		Status          string `json:"status"`
		Model           string `json:"model"`
		PreviousModel   string `json:"previous_model"`
		GateName        string `json:"gate_name"`
		PreviousAttempt int    `json:"previous_attempt"`
		WorkflowState   string `json:"workflow_state"`
		EscalationID    string `json:"escalation_id"`
		Hint            string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("unmarshal redispatch response: %v", err)
	}
	if parsed.TaskID != task.ID || parsed.Status != "redispatched" {
		t.Fatalf("unexpected redispatch response: %+v", parsed)
	}
	if parsed.Model != "gpt-5.2" || parsed.PreviousModel != "gpt-4.1-mini" {
		t.Fatalf("unexpected model swap context: %+v", parsed)
	}
	if parsed.GateName != "design_review" || parsed.PreviousAttempt != 3 {
		t.Fatalf("unexpected gate context: %+v", parsed)
	}
	if parsed.WorkflowState != "escalated" {
		t.Fatalf("workflow_state = %q, want escalated", parsed.WorkflowState)
	}
	if parsed.EscalationID != created.ID {
		t.Fatalf("escalation_id = %q, want %q", parsed.EscalationID, created.ID)
	}
	if !strings.Contains(parsed.Hint, "workspace tarball") {
		t.Fatalf("hint = %q, want tarball reuse message", parsed.Hint)
	}
}

func TestDaemonRedispatchRequiresEscalatedTask(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "codex", Adapter: "test", MaxConcurrent: 1},
	})

	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "project.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating project store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store
	writeRedispatchOwnerWorkflow(t, tmpDir)

	project, err := hostStore.CreateProject(context.Background(), pluginmodel.CreateProject{
		Name:        "Redispatch Project",
		ProcessName: "widget-delivery",
	})
	if err != nil {
		t.Fatalf("creating project: %v", err)
	}
	task, err := store.CreateTask(context.Background(), pluginmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "Not escalated",
		Status:    string(pluginmodel.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("creating task: %v", err)
	}

	taskService := pluginservice.NewTaskService(pluginservice.DepsFromFullStore(hostStore), pluginservice.WithProjectStore(hostStore))
	escStore, err := receiptEscalationStore(t, tmpDir)
	if err != nil {
		t.Fatalf("creating escalation store: %v", err)
	}
	t.Cleanup(func() { _ = escStore.Close() })

	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{
		Lifecycle: newTestDispatchLifecycle(taskService),
		Hydrator:  &mockHydrator{},
	}
	tool := newReceiptFixtureTool(t, reg, mcp.DaemonToolDeps{
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		ConsumerLiveness:   liveConsumer(),
		ProjectRoot:        tmpDir,
		DispatchDeps:       &dispatchDeps,
		ProcessResolver:    newTestProcessResolver(t),
		EscalationProvider: escStore,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "redispatch",
		"task_id": task.ID,
		"model":   "gpt-5.2",
	})
	if !result.IsError {
		t.Fatal("expected redispatch to fail for non-escalated task")
	}
	if text := daemonResultText(t, result); !strings.Contains(text, "not escalated") {
		t.Fatalf("error = %q, want not escalated detail", text)
	}
}

// recordedStateResolver answers a workflow_start_state ask the way the bundled
// plugin does for a task carrying a recorded escalation state: a non-empty
// recorded_state that names a state wins (ADR 0015 rule 1). It exists so a
// host-wiring test does not need to spawn the plugin process.
type recordedStateResolver struct{}

func (recordedStateResolver) ResolveWorkflowStartState(_ context.Context, req mcp.WorkflowStartStateRequest) (mcp.WorkflowStartStateAnswer, error) {
	if req.RecordedState != nil && *req.RecordedState != "" {
		return mcp.WorkflowStartStateAnswer{
			StartState: *req.RecordedState,
			Source:     daemonproto.WorkflowStartSourceRecordedState,
			// The definition the bundled plugin would have mapped against for
			// this fixture task: the project's configured process, which is what
			// the host resolved for the spec (resolver.Resolve("widget-delivery")).
			ProcessName: "widget-delivery",
		}, nil
	}
	return mcp.WorkflowStartStateAnswer{}, errors.New("recordedStateResolver: no recorded state")
}

func writeRedispatchOwnerWorkflow(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const workflow = `process: {name: widget-delivery}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress, executor_action: execute}
 - {name: escalated}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [claimed, escalated]}
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed, escalated]}
 - {from: escalated, to: [in_progress]}
`
	if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
}
