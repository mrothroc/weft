package enqueue_test

// Integration tests that exercise the full host-daemon wiring against this
// plugin's real components: real sqlite store, real services.TaskService
// with the real SDLCPrerequisitePolicy wired through the daemon's neutral
// policy hook, real WorkSessionBeginner backed by storage.WorkSessionStore,
// and the real SQLite enqueuer.
//
// Relocated from internal/mcp/daemon_enqueue_session_integration_test.go in
// the R3 host-test neutralization: every concrete component under test here
// (prerequisite policy, task statuses, work-session persistence, queue
// insert) is plugin-owned, so the integration pin lives with the plugin.
// The mcp-layer logic remains covered by the fake-backed tests in
// internal/mcp/daemon_enqueue_session_test.go.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/model"
	services "wefthq.dev/weft/plugins/weft-local/servicetest"
)

// --- host-side test doubles duplicated from the internal/mcp test package
// (package-local helpers cannot be imported across test packages). ---

type hostNoopExecutor struct{}

func (hostNoopExecutor) Execute(_ context.Context, _ string, _ *executor.Quest) (<-chan executor.Event, error) {
	ch := make(chan executor.Event)
	close(ch)
	return ch, nil
}

func hostTestRegistry(t *testing.T, configs []executor.ExecutorConfig) *executor.ExecutorRegistry {
	t.Helper()
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("test", func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		return hostNoopExecutor{}, nil
	})
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}
	return reg
}

func callHostDaemonTool(t *testing.T, tool *mcp.DaemonTool, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = args

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle returned unexpected error: %v", err)
	}
	return result
}

func hostDaemonResultText(t *testing.T, result *gomcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("result has no content")
	}
	return result.Content[0].(gomcp.TextContent).Text
}

type hostMockHydrator struct{}

func (m *hostMockHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	return &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    taskID,
			Title: "Test task",
		},
	}, nil
}

type hostTaskCreator struct {
	counter atomic.Int64
}

func (m *hostTaskCreator) CreateTask(_ context.Context, _, _, _, _ string) (string, error) {
	id := m.counter.Add(1)
	return fmt.Sprintf("%d", 1234567890+id), nil
}

type hostDispatchLifecycle struct {
	svc *services.TaskService
}

func newHostDispatchLifecycle(svc *services.TaskService) mcp.DispatchLifecycle {
	if svc == nil {
		return nil
	}
	return &hostDispatchLifecycle{svc: svc}
}

func (l *hostDispatchLifecycle) Get(ctx context.Context, taskID string) (*mcp.DispatchTask, error) {
	task, err := l.svc.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, nil
	}
	return &mcp.DispatchTask{
		ID:        task.ID,
		Title:     task.Title,
		Status:    string(task.Status),
		ProjectID: task.ProjectID,
		ReleaseID: task.ReleaseID,
	}, nil
}

func (l *hostDispatchLifecycle) ProjectProcessNameForTask(ctx context.Context, taskID string) (string, error) {
	return l.svc.ProjectProcessNameForTask(ctx, taskID)
}

func (l *hostDispatchLifecycle) ReopenForRedispatch(ctx context.Context, taskID, reason, claimant string) error {
	_, err := l.svc.TransitionTask(ctx, taskID, services.TaskTransitionCommand{Status: weftlocalmodel.TaskStatusInProgress, Reason: reason, Force: true, ClaimedBy: claimant})
	return err
}

func (l *hostDispatchLifecycle) RestoreEscalated(ctx context.Context, taskID, reason string) error {
	_, err := l.svc.TransitionTaskAndClearClaim(ctx, taskID, services.TaskClearClaimCommand{Status: weftlocalmodel.TaskStatusEscalated, Reason: reason, Force: true})
	return err
}

func (l *hostDispatchLifecycle) EscalatedState() string {
	return string(weftlocalmodel.TaskStatusEscalated)
}

// integrationDaemonTool builds a daemon tool with the real plumbing
// described above. Returns the wired tool, the sqlite store (for
// post-test assertions on the work_sessions table), and the task service
// (for fixtures).
func integrationDaemonTool(t *testing.T) (*mcp.DaemonTool, *services.SQLiteStore, *services.TaskService) {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := services.NewSQLiteStore(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store

	policy := weftlocal.NewSDLCPrerequisitePolicy()
	taskSvc := services.NewTaskService(hostStore,
		services.WithProjectStore(hostStore),
		services.WithPrerequisitePolicy(policy),
	)

	reg := hostTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	dispatchDeps := mcp.DispatchDeps{
		Lifecycle: newHostDispatchLifecycle(taskSvc),
		Hydrator:  &hostMockHydrator{},
	}
	// Wiring under test: the host deps end-to-end.
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		LocalEnqueuer:       mcp.NewLocalEnqueuer(reg, guardedQueueFixture(t, store)),
		DispatchDeps:        &dispatchDeps,
		ProcessResolver:     fixtureresolver.New(t),
		WorkSessionBeginner: sqliteWorkSessionBeginner{svc: services.NewWorkSessionService(hostStore)},
		PrerequisitePolicy: func(ctx context.Context, task mcp.DispatchTask, force bool) (mcp.PrerequisiteResult, error) {
			modelTask, err := taskSvc.Get(ctx, task.ID)
			if err != nil {
				return mcp.PrerequisiteResult{}, err
			}
			res, err := policy.CheckPrerequisites(ctx, modelTask, force)
			if err != nil {
				return mcp.PrerequisiteResult{}, err
			}
			primers := make([]mcp.PrimerRef, len(res.RequiredPrimers))
			for i, primer := range res.RequiredPrimers {
				primers[i] = mcp.PrimerRef{Type: primer.Type, State: primer.State}
			}
			return mcp.PrerequisiteResult{
				MayBegin:        res.MayBegin,
				Reason:          res.Reason,
				RequiredPrimers: primers,
			}, nil
		},
		TaskCreator: &hostTaskCreator{},
	})

	return tool, store, taskSvc
}

type sqliteWorkSessionBeginner struct {
	svc *services.WorkSessionService
}

func (b sqliteWorkSessionBeginner) BeginWorkSession(ctx context.Context, p mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	sess, _, err := b.svc.BeginOrResume(ctx, weftlocalmodel.BeginWorkSession{
		AgentID:         p.AgentID,
		TaskID:          p.TaskID,
		ReleaseID:       p.ReleaseID,
		RepoRoot:        p.RepoRoot,
		ExecutionSource: p.ExecutionSource,
		Metadata:        p.Metadata,
	})
	if err != nil {
		return nil, err
	}
	return &mcp.WorkSessionRecord{ID: sess.ID}, nil
}

func (b sqliteWorkSessionBeginner) EndWorkSession(ctx context.Context, id string, status string) error {
	_, err := b.svc.End(ctx, id, weftlocalmodel.WorkSessionStatus(status))
	return err
}

func TestIntegration_Enqueue_BlocksOnNeedsDesign_RealSqlite(t *testing.T) {
	tool, store, _ := integrationDaemonTool(t)
	ctx := context.Background()
	hostStore := store

	project, err := hostStore.CreateProject(ctx, weftlocalmodel.CreateProject{Name: "proj-integ"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, weftlocalmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "needs primer",
		Status:    string(weftlocalmodel.TaskStatusNeedsDesign),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	result := callHostDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  task.ID,
		"executor": "test",
		"workflow": "simple-pipeline",
	})

	if !result.IsError {
		t.Fatal("expected dispatch-blocked error from real SDLCPrerequisitePolicy")
	}
	text := hostDaemonResultText(t, result)
	if !strings.Contains(text, "dispatch blocked") {
		t.Errorf("missing dispatch-blocked prefix in %q", text)
	}
	if !strings.Contains(text, "type=design state=approved") {
		t.Errorf("missing structured primer descriptor in %q", text)
	}
	if !strings.Contains(text, "needs_design") {
		t.Errorf("missing status context in %q", text)
	}

	// No session row should have been created.
	sessions, err := hostStore.ListWorkSessions(ctx, services.WorkSessionFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListWorkSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("expected 0 work_sessions rows on blocked dispatch, got %d", len(sessions))
	}
}

func TestIntegration_Enqueue_AllowsAndPersistsSession_RealSqlite(t *testing.T) {
	tool, store, _ := integrationDaemonTool(t)
	ctx := context.Background()
	hostStore := store

	project, err := hostStore.CreateProject(ctx, weftlocalmodel.CreateProject{Name: "proj-integ"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, weftlocalmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "ready",
		Status:    string(weftlocalmodel.TaskStatusReadyForImplementation),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	result := callHostDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  task.ID,
		"executor": "test",
		"workflow": "simple-pipeline",
	})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", hostDaemonResultText(t, result))
	}

	// Real persisted session row should now exist for this task.
	sessions, err := hostStore.ListWorkSessions(ctx, services.WorkSessionFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListWorkSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 work_sessions row, got %d", len(sessions))
	}
	sess := sessions[0]
	if sess.AgentID != mcp.WorkSessionAgentEnqueue {
		t.Errorf("AgentID = %q, want %q", sess.AgentID, mcp.WorkSessionAgentEnqueue)
	}
	if sess.ExecutionSource != mcp.WorkSessionSourceEnqueue {
		t.Errorf("ExecutionSource = %q, want %q", sess.ExecutionSource, mcp.WorkSessionSourceEnqueue)
	}
	if sess.Status != weftlocalmodel.WorkSessionStatusActive {
		t.Errorf("Status = %q, want active (post-enqueue)", sess.Status)
	}
}
