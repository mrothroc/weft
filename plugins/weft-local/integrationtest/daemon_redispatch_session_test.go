package integrationtest

// Tests for handleRedispatch work-session attachment. Redispatch always opens
// a FRESH session — an escalated-then-resumed attempt is structurally a new
// attempt for audit.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	pluginmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// buildRedispatchFixture mirrors the setup used by TestDaemonRedispatch
// in daemon_escalation_test.go. Returns the wired daemon tool plus the
// task we just put into escalated status so the test can drive
// handleRedispatch end-to-end with the optional WorkSessionBeginner
// substituted in.
func buildRedispatchFixture(t *testing.T, beginner mcp.WorkSessionBeginner) (*mcp.DaemonTool, *pluginmodel.Task, *enqueueTestEnqueuer) {
	t.Helper()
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

	if _, err := escStore.CreateEscalation(context.Background(), &escalation.Escalation{
		TaskID:       task.ID,
		Question:     "Need a different model",
		ExecutorName: "codex",
		Metadata: map[string]string{
			"workflow_state":   "escalated",
			"model":            "gpt-4.1-mini",
			"gate_name":        "design_review",
			"attempt_count":    "3",
			"workspace_uri":    "gs://bucket/tenant/task/workspace.tar.gz",
			"workspace_sha256": "deadbeef",
		},
	}); err != nil {
		t.Fatalf("creating escalation: %v", err)
	}

	enqueuer := &enqueueTestEnqueuer{receiptRoot: tmpDir}
	uploader := &enqueueTestUploader{
		result: &daemonproto.WorkspaceUploadResult{
			ArtifactURI: "artifact://workspace.tar.gz",
			SHA256:      "ignored",
		},
	}
	dispatchDeps := mcp.DispatchDeps{
		Lifecycle: newTestDispatchLifecycle(taskService),
		Hydrator: &mockHydrator{
			title: "Redispatch session test",
		},
	}
	tool := newReceiptFixtureTool(t, reg, mcp.DaemonToolDeps{
		Enqueuer:            enqueuer,
		LocalEnqueuer:       enqueuer,
		WorkspaceUploader:   uploader,
		ConsumerLiveness:    liveConsumer(),
		ProjectRoot:         tmpDir,
		DispatchDeps:        &dispatchDeps,
		ProcessResolver:     newTestProcessResolver(t),
		EscalationProvider:  escStore,
		WorkSessionBeginner: beginner,
	})

	return tool, task, enqueuer
}

func TestRedispatch_AttachesFreshSession(t *testing.T) {
	beginner := &sessionFakeBeginner{}
	tool, task, eq := buildRedispatchFixture(t, beginner)

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "redispatch",
		"task_id": task.ID,
		"model":   "gpt-5.2",
	})
	if result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}

	if beginner.beginCalls.Load() != 1 {
		t.Fatalf("Begin called %d times, want 1", beginner.beginCalls.Load())
	}
	beg := beginner.lastBegin.Load()
	if beg == nil {
		t.Fatal("Begin was not invoked")
	}
	if beg.AgentID != mcp.WorkSessionAgentRedispatch {
		t.Errorf("AgentID = %q, want %q", beg.AgentID, mcp.WorkSessionAgentRedispatch)
	}
	if beg.ExecutionSource != mcp.WorkSessionSourceRedispatch {
		t.Errorf("ExecutionSource = %q, want %q", beg.ExecutionSource, mcp.WorkSessionSourceRedispatch)
	}
	if beg.TaskID != task.ID {
		t.Errorf("TaskID = %q, want %q", beg.TaskID, task.ID)
	}
	if beg.Metadata["escalation_id"] == "" {
		t.Error("expected escalation_id stamped into session Metadata")
	}

	// Successful submit must not abandon the session.
	if beginner.endCalls.Load() != 0 {
		t.Errorf("End called %d times, want 0 (session stays active across redispatch)", beginner.endCalls.Load())
	}

	// Result envelope includes the session id.
	var parsed struct {
		SessionID string `json:"session_id"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Status != "redispatched" {
		t.Errorf("Status = %q, want redispatched", parsed.Status)
	}
	if parsed.SessionID == "" {
		t.Error("expected non-empty SessionID")
	}

	// Quest spec posted to enqueuer carries the session id.
	var quest map[string]any
	if err := json.Unmarshal(eq.lastReq.TaskSpec, &quest); err != nil {
		t.Fatalf("parse quest: %v", err)
	}
	ctx, _ := quest["context"].(map[string]any)
	extra, _ := ctx["extra"].(map[string]any)
	if extra[mcp.WorkSessionExtraKey] != parsed.SessionID {
		t.Errorf("quest.extra[%s] = %v, want %q", mcp.WorkSessionExtraKey, extra[mcp.WorkSessionExtraKey], parsed.SessionID)
	}
}

func TestRedispatch_NoBeginner_BackCompat(t *testing.T) {
	tool, task, eq := buildRedispatchFixture(t, nil)

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "redispatch",
		"task_id": task.ID,
		"model":   "gpt-5.2",
	})
	if result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}
	var parsed struct {
		SessionID    string `json:"session_id"`
		Status       string `json:"status"`
		AdmissionKey string `json:"admission_key"`
		RunID        string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Status != "redispatched" {
		t.Errorf("Status = %q, want redispatched", parsed.Status)
	}
	// Exclusive preliminary ownership (AC8): the required provider reservation supplies the session even without a legacy beginner.
	if parsed.SessionID == "" {
		t.Fatal("receipt-owned session missing without legacy beginner")
	}
	journal := admissionstore.New(filepath.Join(eq.receiptRoot, ".weft", "daemon.db"))
	view, err := journal.InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: parsed.AdmissionKey, RunID: parsed.RunID}, "test")
	if err != nil {
		t.Fatal(err)
	}
	// Mandatory preflight: accepted redispatch retains the exact provider-owned reservation and receipt binding.
	if view.Record.SessionRef != parsed.SessionID || view.Submission.Outcome != "accepted" || view.Submission.Provider == nil || view.Submission.Provider.Binding.PreparationID == "" || view.Submission.Provider.Binding.TaskID != task.ID || view.Submission.Provider.AcceptedReceipt == nil || view.Submission.Provider.AcceptedReceipt.Binding != view.Submission.Provider.Binding {
		t.Fatal("redispatch lost exact reservation/accepted receipt identity")
	}
}
