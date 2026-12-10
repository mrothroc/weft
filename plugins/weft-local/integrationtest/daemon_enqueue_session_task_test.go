package integrationtest

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	pluginmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func newSessionSQLiteStore(t *testing.T) *pluginsqlite.SQLiteStore {
	t.Helper()

	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// daemonPolicyClosureStub satisfies the PrerequisitePolicyFunc by
// returning a canned PrerequisiteResult. Tracks whether the closure was
// invoked.
type daemonPolicyClosureStub struct {
	result   mcp.PrerequisiteResult
	err      error
	called   atomic.Int32
	lastTask atomic.Value
}

func (s *daemonPolicyClosureStub) Check(_ context.Context, task mcp.DispatchTask, _ bool) (mcp.PrerequisiteResult, error) {
	s.called.Add(1)
	if task.ID != "" {
		s.lastTask.Store(task.ID)
	}
	return s.result, s.err
}

func TestEnqueueTaskBased_BlocksOnPrerequisite(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	sqliteStore := newSessionSQLiteStore(t)

	// Create a task in the sqlite store and seed it onto the daemon tool
	// via a wired DispatchDeps. The task content is irrelevant — the
	// policy stub will reject regardless.
	ctx := context.Background()
	hostStore := sqliteStore
	project, err := hostStore.CreateProject(ctx, pluginmodel.CreateProject{Name: "p1"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := sqliteStore.CreateTask(ctx, pluginmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "needs primer",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	taskSvc := pluginservice.NewTaskService(pluginservice.DepsFromFullStore(hostStore))
	dispatchDeps := mcp.DispatchDeps{
		Lifecycle: newTestDispatchLifecycle(taskSvc),
		Hydrator:  &mockHydrator{},
	}

	policy := &daemonPolicyClosureStub{result: mcp.PrerequisiteResult{
		MayBegin: false,
		Reason:   "needs an approved design",
		RequiredPrimers: []mcp.PrimerRef{
			{Type: "design", State: "approved"},
		},
	}}
	beginner := &sessionFakeBeginner{}
	tool, _ := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
		ProcessResolver:     newTestProcessResolver(t),
		DispatchDeps:        &dispatchDeps,
		PrerequisitePolicy:  policy.Check,
		WorkSessionBeginner: beginner,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"workflow": "simple-pipeline",
		"task_id":  task.ID,
		"executor": "test",
	})

	if !result.IsError {
		t.Fatal("expected dispatch-blocked error from policy")
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, "dispatch blocked") {
		t.Errorf("missing dispatch-blocked prefix in %q", text)
	}
	if !strings.Contains(text, "needs an approved design") {
		t.Errorf("missing reason in %q", text)
	}
	if !strings.Contains(text, "type=design state=approved") {
		t.Errorf("missing structured primer in %q", text)
	}

	if policy.called.Load() != 1 {
		t.Errorf("policy called %d times, want 1", policy.called.Load())
	}
	// Begin MUST NOT have been called when the policy blocks dispatch.
	if beginner.beginCalls.Load() != 0 {
		t.Errorf("Begin called %d times despite policy block, want 0", beginner.beginCalls.Load())
	}
}

func TestEnqueueTaskBased_AllowsAndAttachesSession(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	sqliteStore := newSessionSQLiteStore(t)

	ctx := context.Background()
	hostStore := sqliteStore
	project, err := hostStore.CreateProject(ctx, pluginmodel.CreateProject{Name: "p1"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := sqliteStore.CreateTask(ctx, pluginmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "ready",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	taskSvc := pluginservice.NewTaskService(pluginservice.DepsFromFullStore(hostStore))
	dispatchDeps := mcp.DispatchDeps{
		Lifecycle: newTestDispatchLifecycle(taskSvc),
		Hydrator:  &mockHydrator{},
	}

	policy := &daemonPolicyClosureStub{result: mcp.PrerequisiteResult{MayBegin: true}}
	beginner := &sessionFakeBeginner{}
	tool, _ := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
		ProcessResolver:     newTestProcessResolver(t),
		DispatchDeps:        &dispatchDeps,
		PrerequisitePolicy:  policy.Check,
		WorkSessionBeginner: beginner,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"workflow": "simple-pipeline",
		"task_id":  task.ID,
		"executor": "test",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if policy.called.Load() != 1 {
		t.Errorf("policy called %d times, want 1", policy.called.Load())
	}
	if beginner.beginCalls.Load() != 1 {
		t.Errorf("Begin called %d times, want 1", beginner.beginCalls.Load())
	}
	// Begin should propagate the task's ReleaseID (empty in this fixture)
	// + the daemon-local AgentID.
	beg := beginner.lastBegin.Load()
	if beg == nil || beg.AgentID != mcp.WorkSessionAgentEnqueue {
		t.Errorf("AgentID lost in Begin, got %+v", beg)
	}
	if beg.TaskID != task.ID {
		t.Errorf("TaskID lost in Begin, got %q want %q", beg.TaskID, task.ID)
	}
	// Result must surface session id.
	var parsed struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if parsed.SessionID == "" {
		t.Error("expected non-empty SessionID on allowed dispatch")
	}
}
