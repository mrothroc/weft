package pluginserver

// TestSchedulerLease_SelectionNeverYieldsRedispatchedTasks — the pin test for
// the scheduler's half of the redispatch asymmetry.
//
// The worker lease path adopts a redispatch reservation
// (TaskService.AdoptRedispatchClaim, bridge_daemon_worker.go handleLease); the
// scheduler path has no equivalent because it never receives a redispatched
// task in the first place. Redispatch reopens the task as status in_progress
// and claims it with daemonproto.RedispatchClaimant, and scheduler selection
// excludes that state on TWO independent grounds:
//
//   - Dispatchable: plugins/weft-local/queue_listing.go sdlcDispatchableStatuses
//     admits only todo and ready_for_implementation, so in_progress is not
//     dispatchable; and
//   - LeaseHeld: queue_listing.go sets LeaseHeld from ClaimedBy != "", and
//     internal/daemon/scheduler/selector.go SelectWork skips any candidate that
//     is not Dispatchable or is LeaseHeld.
//
// Redispatch submits to the TASK QUEUE (internal/mcp daemon_redispatch.go →
// LocalEnqueuer → task_queue), which the worker path leases; the scheduler
// leases from SDLCQueueProvider over the SDLC store.
//
// A redispatched task is BOTH in_progress AND claimed, so a single fixture
// would let each mutation pass vacuously (admitting in_progress still leaves
// LeaseHeld excluding it, and vice versa). Each arm therefore asserts both the
// candidate shape it depends on and the lease outcome. LeaseHeld is isolated
// behaviourally by a claimed todo task. Dispatchable can only be isolated at
// the candidate-shape level: the storage CHECK forbids an unclaimed
// in_progress task, so every constructible in_progress task is also LeaseHeld
// and admitting in_progress alone changes no lease outcome. The (non-fatal)
// shape assertion is what catches that mutation.
//
//	dispatchable_todo_is_leased              (positive control)
//	redispatched_task_is_never_selected      (the pin; Dispatchable AND LeaseHeld)
//	in_progress_without_sentinel_is_never_selected   (Dispatchable, shape-level)
//	claimed_but_dispatchable_todo_is_never_selected  (isolates LeaseHeld)

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// redispatchFixture is one isolated store + real scheduler backend, plus the
// project/release a task is seeded into.
type redispatchFixture struct {
	plugin    *weftlocal.Plugin
	backend   *daemonSchedulerBackend
	taskSvc   *service.TaskService
	store     *pluginsqlite.SQLiteStore
	projectID string
	releaseID string
}

// newRedispatchFixture builds the REAL scheduler lease path: the same
// newDaemonSchedulerBackend the daemon bridge composes, whose SDLCQueueProvider
// carries the real taskClaimAdapter over a real SQLite store.
func newRedispatchFixture(t testing.TB) *redispatchFixture {
	t.Helper()
	return newRedispatchFixtureAtRoot(t, t.TempDir())
}

func newRedispatchFixtureAtRoot(t testing.TB, tmpDir string) *redispatchFixture {
	t.Helper()
	schedulerPrivateHome(t)
	ctx := context.Background()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(tmpDir))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	backend, err := newDaemonSchedulerBackend(plugin)
	if err != nil {
		t.Fatalf("newDaemonSchedulerBackend: %v", err)
	}

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "scheduler redispatch asymmetry"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{
		ProjectID: project.ID,
		Name:      "r1",
		Status:    "in_progress",
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}

	return &redispatchFixture{
		plugin:    plugin,
		backend:   backend,
		taskSvc:   service.NewTaskService(service.DepsFromFullStore(store)),
		store:     store,
		projectID: project.ID,
		releaseID: release.ID,
	}
}

func (f *redispatchFixture) createTask(t testing.TB, title string) string {
	t.Helper()
	task, err := f.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: f.projectID,
		ReleaseID: f.releaseID,
		Title:     title,
		Status:    string(model.TaskStatusTodo),
	}, activeReleaseFixtureApproval())
	if err != nil {
		t.Fatalf("Create task %q: %v", title, err)
	}
	return task.ID
}

// assertLifecycle pins the seeded state so a mutation cannot be excused by a
// fixture that quietly failed to reach the state the arm claims to test.
func (f *redispatchFixture) assertLifecycle(t *testing.T, taskID string, wantStatus model.TaskStatus, wantClaimedBy string) {
	t.Helper()
	task, err := f.store.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("GetTask(%s): %v", taskID, err)
	}
	if task.Status != wantStatus {
		t.Fatalf("task status = %q, want %q", task.Status, wantStatus)
	}
	if task.ClaimedBy != wantClaimedBy {
		t.Fatalf("task claimed_by = %q, want %q", task.ClaimedBy, wantClaimedBy)
	}
}

// assertCandidateShape reads the plugin's own frontier computation so the arm
// documents exactly which selection property it isolates. It is deliberately
// non-fatal: an arm records the shape mismatch AND still drives the lease, so a
// mutation that widens selection is caught by the lease outcome too, not only
// by this guard.
func (f *redispatchFixture) assertCandidateShape(t *testing.T, taskID string, wantDispatchable, wantLeaseHeld bool) {
	t.Helper()
	candidates, _, err := weftlocal.ListWorkForScopes(context.Background(), f.store, []string{f.releaseID})
	if err != nil {
		t.Fatalf("ListWorkForScopes: %v", err)
	}
	for _, c := range candidates {
		if c.ID != taskID {
			continue
		}
		if c.Dispatchable != wantDispatchable || c.LeaseHeld != wantLeaseHeld {
			t.Errorf("candidate %s: Dispatchable=%v LeaseHeld=%v, want Dispatchable=%v LeaseHeld=%v",
				taskID, c.Dispatchable, c.LeaseHeld, wantDispatchable, wantLeaseHeld)
		}
		return
	}
	t.Errorf("task %s missing from the frontier candidates %+v", taskID, candidates)
}

func (f *redispatchFixture) lease(t *testing.T) (daemon.WorkLease, error) {
	t.Helper()
	return f.backend.queue.Lease(context.Background(), daemon.FrontierWindow{IDs: []string{f.releaseID}})
}

func TestSchedulerLease_SelectionNeverYieldsRedispatchedTasks(t *testing.T) {
	t.Run("dispatchable_todo_is_leased", func(t *testing.T) {
		f := newRedispatchFixture(t)
		taskID := f.createTask(t, "plain todo")
		f.assertLifecycle(t, taskID, model.TaskStatusTodo, "")
		f.assertCandidateShape(t, taskID, true, false)

		lease, err := f.lease(t)
		if err != nil {
			t.Fatalf("Lease() error = %v, want the todo task leased", err)
		}
		if lease.Item.Key != taskID {
			t.Fatalf("leased %q, want %q", lease.Item.Key, taskID)
		}
		if lease.LeaseToken == "" {
			t.Fatal("LeaseToken empty")
		}
		f.assertLifecycle(t, taskID, model.TaskStatusClaimed, schedulerAgentID)
	})

	t.Run("redispatched_task_is_never_selected", func(t *testing.T) {
		f := newRedispatchFixture(t)
		ctx := context.Background()
		taskID := f.createTask(t, "redispatched")
		if _, err := f.taskSvc.Claim(ctx, taskID, schedulerAgentID); err != nil {
			t.Fatalf("pre-redispatch Claim: %v", err)
		}
		// Exactly what handleTaskReopenForRedispatch does (bridge_daemon_dispatch_mcp.go):
		// reopen to in_progress carrying the redispatch sentinel as the claimant.
		if _, err := f.taskSvc.TransitionTask(ctx, taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "daemon redispatch with model gpt-5", Force: true, ClaimedBy: daemonproto.RedispatchClaimant}); err != nil {
			t.Fatalf("ReopenForRedispatch: %v", err)
		}
		f.assertLifecycle(t, taskID, model.TaskStatusInProgress, daemonproto.RedispatchClaimant)
		f.assertCandidateShape(t, taskID, false, true)

		if _, err := f.lease(t); !errors.Is(err, daemon.ErrNoWork) {
			t.Fatalf("Lease() error = %v, want daemon.ErrNoWork: a redispatched task must never be selected", err)
		}
		f.assertLifecycle(t, taskID, model.TaskStatusInProgress, daemonproto.RedispatchClaimant)
	})

	t.Run("in_progress_without_sentinel_is_never_selected", func(t *testing.T) {
		f := newRedispatchFixture(t)
		ctx := context.Background()
		taskID := f.createTask(t, "in progress, ordinary owner")
		// in_progress is unreachable from todo without force, and the storage
		// CHECK requires a non-empty claimant for in_progress, so this task is
		// LeaseHeld too: only the shape assertion below isolates Dispatchable.
		if _, err := f.taskSvc.TransitionTask(ctx, taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "work in flight", Force: true, ClaimedBy: "some-agent"}); err != nil {
			t.Fatalf("Transition to in_progress: %v", err)
		}
		f.assertLifecycle(t, taskID, model.TaskStatusInProgress, "some-agent")
		f.assertCandidateShape(t, taskID, false, true)

		if _, err := f.lease(t); !errors.Is(err, daemon.ErrNoWork) {
			t.Fatalf("Lease() error = %v, want daemon.ErrNoWork: in_progress is not dispatchable", err)
		}
	})

	t.Run("claimed_but_dispatchable_todo_is_never_selected", func(t *testing.T) {
		f := newRedispatchFixture(t)
		ctx := context.Background()
		taskID := f.createTask(t, "claimed, back at todo")
		if _, err := f.taskSvc.Claim(ctx, taskID, "some-agent"); err != nil {
			t.Fatalf("Claim: %v", err)
		}
		// Transition never clears the claim unless the target leaves the claim
		// lifecycle (see service applyClaimantLifecyclePatch), so claimed→todo
		// yields the real Dispatchable=true + LeaseHeld=true state: the todo
		// status is leasable in principle, and only LeaseHeld excludes it.
		if _, err := f.taskSvc.TransitionTask(ctx, taskID, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "released back to the frontier"}); err != nil {
			t.Fatalf("Transition to todo: %v", err)
		}
		f.assertLifecycle(t, taskID, model.TaskStatusTodo, "some-agent")
		f.assertCandidateShape(t, taskID, true, true)

		if _, err := f.lease(t); !errors.Is(err, daemon.ErrNoWork) {
			t.Fatalf("Lease() error = %v, want daemon.ErrNoWork: a held lease must not be handed out twice", err)
		}
		f.assertLifecycle(t, taskID, model.TaskStatusTodo, "some-agent")
	})
}
