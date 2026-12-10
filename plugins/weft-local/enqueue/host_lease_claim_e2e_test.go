package enqueue_test

// End-to-end coverage of the SQLite enqueue/lease/claim/complete flow:
// the host daemon tool submits into the plugin's SQLite queue, a worker
// leases the row, and the task service claims and completes the task.
// Relocated from internal/cli/daemon_scheduler_test.go in the R3 host-test
// neutralization: every behavior asserted here (queue row shape, lease
// claim-for-worker, status/claim bookkeeping) is owned by this plugin.

import (
	"context"
	"path/filepath"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/model"
	services "wefthq.dev/weft/plugins/weft-local/servicetest"
)

func TestDaemonEnqueueLeaseClaimsLocalTaskWithWorkerIdentity(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := services.NewSQLiteStore(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store

	project, err := hostStore.CreateProject(ctx, weftlocalmodel.CreateProject{Name: "daemon enqueue claim"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, weftlocalmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "claim me through enqueue",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	reg := iexecutor.NewExecutorRegistry()
	reg.RegisterAdapter("test", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return noopInternalExecutor{}, nil
	})
	if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "codex", Adapter: "test"}}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	taskSvc := services.NewTaskService(hostStore)
	// No DispatchLifecycle and no PrerequisitePolicy are wired: this tool
	// exercises no SDLC prerequisite enforcement, so an existing-task dispatch
	// proceeds unimpeded (the enqueue/lease/claim round-trip under test).
	// handleEnqueue only fails closed when enforcement is EXPECTED — a wired
	// lifecycle with a missing policy — which is not this configuration.
	dispatchDeps := mcp.DispatchDeps{Hydrator: c2LeaseTestHydrator{}}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		LocalEnqueuer:   mcp.NewLocalEnqueuer(reg, guardedQueueFixture(t, store)),
		DispatchDeps:    &dispatchDeps,
		ProcessResolver: fixtureresolver.New(t),
	})

	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{
		"action":   "enqueue",
		"task_id":  task.ID,
		"executor": "codex",
		"force":    true,
		"workflow": "simple-pipeline",
	}
	result, err := tool.Handle(ctx, req)
	if err != nil {
		t.Fatalf("daemon enqueue Handle: %v", err)
	}
	if result.IsError {
		t.Fatalf("daemon enqueue returned error: %s", result.Content[0].(gomcp.TextContent).Text)
	}

	const workerID = "worker-codex"
	leaser := services.NewSQLiteTaskLeaser(store.DB(), workerID, []string{"codex", "engine"})
	rec, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	lease, err := queuepayload.DecodeQueueLease(rec)
	if err != nil {
		t.Fatalf("DecodeQueueLease: %v", err)
	}
	if lease.TaskID != task.ID {
		t.Fatalf("leased task ID = %q, want %q", lease.TaskID, task.ID)
	}

	// The completion lock is now protocol-backed: the host's storeTaskLocker
	// routes daemon_lock over the plugin, whose handler performs this same
	// claim-for-locker before setting LockedBy (covered end-to-end by the
	// plugin-side TestDaemonLock_RoundTrip and the host wire-contract test
	// TestStoreTaskLocker_RoutesDaemonLockUnlock). Here we assert the leased
	// task is claimable by the worker — the SQLite enqueue/lease/claim/complete
	// flow this test owns.
	if _, err := taskSvc.Claim(ctx, lease.TaskID, workerID); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	got, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != weftlocalmodel.TaskStatusClaimed {
		t.Fatalf("status = %q, want %q", got.Status, weftlocalmodel.TaskStatusClaimed)
	}
	if got.ClaimedBy != workerID {
		t.Fatalf("claimed_by = %q, want %q", got.ClaimedBy, workerID)
	}
	if got.ClaimedAt == nil {
		t.Fatal("claimed_at is nil, want populated timestamp")
	}

	if _, err := taskSvc.TransitionTask(ctx, task.ID, pluginservice.TaskTransitionCommand{Status: weftlocalmodel.TaskStatusInProgress}); err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.Complete(ctx, task.ID, workerID, "worker completed leased task"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	completed, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask completed: %v", err)
	}
	if completed.Status != weftlocalmodel.TaskStatusCompleted {
		t.Fatalf("completed status = %q, want %q", completed.Status, weftlocalmodel.TaskStatusCompleted)
	}
	if completed.CompletedAt == nil {
		t.Fatal("completed_at is nil, want populated timestamp")
	}
	if completed.ClaimedBy != "" {
		t.Fatalf("completed claimed_by = %q, want cleared", completed.ClaimedBy)
	}
	if completed.ClaimedAt != nil {
		t.Fatalf("completed claimed_at = %v, want nil", completed.ClaimedAt)
	}
}

type c2LeaseTestHydrator struct{}

func (c2LeaseTestHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*iexecutor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	return &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			ID:    taskID,
			Title: "claim me through enqueue",
		},
	}, nil
}

type noopInternalExecutor struct{}

func (noopInternalExecutor) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	ch := make(chan iexecutor.Event)
	close(ch)
	return ch, nil
}
