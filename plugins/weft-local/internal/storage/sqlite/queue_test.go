package sqlite

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestQueue_LeasePendingTask(t *testing.T) {
	s := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(s.DB(), "worker-1", []string{"codex", "engine"})
	ctx := context.Background()

	rawPayload := []byte(`{"task_spec":{"title":"lease me"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`)
	err := leaser.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     "task-1",
		RawPayload: rawPayload,
		Priority:   10,
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	lease, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	if lease.LeaseToken != lease.RowID {
		t.Fatalf("LeaseToken = %q, want %q", lease.LeaseToken, lease.RowID)
	}
	if lease.TaskID != "task-1" {
		t.Fatalf("TaskID = %q, want %q", lease.TaskID, "task-1")
	}
	if string(lease.RawPayload) != string(rawPayload) {
		t.Fatalf("RawPayload = %s, want %s", string(lease.RawPayload), string(rawPayload))
	}
	if lease.LeaseTimeout != 5*time.Minute {
		t.Fatalf("LeaseTimeout = %v, want %v", lease.LeaseTimeout, 5*time.Minute)
	}

	var status, leasedBy string
	if err := s.DB().QueryRowContext(ctx, `SELECT status, leased_by FROM task_queue WHERE task_id = ?`, "task-1").Scan(&status, &leasedBy); err != nil {
		t.Fatalf("query task_queue: %v", err)
	}
	if status != queueStatusLeased {
		t.Fatalf("status = %q, want %q", status, queueStatusLeased)
	}
	if leasedBy != "worker-1" {
		t.Fatalf("leased_by = %q, want %q", leasedBy, "worker-1")
	}
}

func TestQueue_ErrQueueEmptyOnEmptyQueue(t *testing.T) {
	s := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(s.DB(), "worker-1", []string{"codex", "engine"})

	_, err := leaser.LeaseTask(context.Background())
	if !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("LeaseTask error = %v, want ErrQueueEmpty", err)
	}
}

func TestQueue_ReclaimExpiredLease(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	worker1 := NewSQLiteTaskLeaser(s.DB(), "worker-1", []string{"codex", "engine"})
	worker1.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceProject)
	if err := worker1.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     "task-1",
		RawPayload: []byte(`{"task_spec":{"title":"reclaim me"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	if _, err := worker1.LeaseTask(ctx); err != nil {
		t.Fatalf("worker1 LeaseTask: %v", err)
	}

	if _, err := s.DB().ExecContext(ctx, `UPDATE task_queue SET lease_expires_at = datetime('now', '-10 minutes') WHERE task_id = ?`, "task-1"); err != nil {
		t.Fatalf("expire lease: %v", err)
	}

	worker2 := NewSQLiteTaskLeaser(s.DB(), "worker-2", []string{"codex", "engine"})
	lease, err := worker2.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("worker2 LeaseTask: %v", err)
	}
	if lease.TaskID != "task-1" {
		t.Fatalf("TaskID = %q, want %q", lease.TaskID, "task-1")
	}

	var leasedBy string
	if err := s.DB().QueryRowContext(ctx, `SELECT leased_by FROM task_queue WHERE task_id = ?`, "task-1").Scan(&leasedBy); err != nil {
		t.Fatalf("query leased_by: %v", err)
	}
	if leasedBy != "worker-2" {
		t.Fatalf("leased_by = %q, want %q", leasedBy, "worker-2")
	}

	// The terminal row names the worker that held the LAST lease, not the one
	// whose lease expired.
	if err := worker2.UpdateStatus(ctx, lease.LeaseToken, queueStatusCompleted); err != nil {
		t.Fatalf("worker2 UpdateStatus: %v", err)
	}
	assertTerminalQueueColumns(t, s, "task-1", "worker-2")
}

func TestQueue_NoDuplicateLeasingUnderConcurrentCalls(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	seed := NewSQLiteTaskLeaser(s.DB(), "seed", []string{"codex", "engine"})
	if err := seed.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     "task-1",
		RawPayload: []byte(`{"task_spec":{"title":"one task"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var (
		wg       sync.WaitGroup
		start    = make(chan struct{})
		mu       sync.Mutex
		success  int
		noTasks  int
		otherErr error
	)

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start

			leaser := NewSQLiteTaskLeaser(s.DB(), "worker-concurrent-"+time.Now().Add(time.Duration(i)*time.Nanosecond).Format("150405.000000000"), []string{"codex", "engine"})
			lease, err := leaser.LeaseTask(ctx)

			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				if lease == nil || lease.TaskID != "task-1" {
					otherErr = errors.New("unexpected lease result")
					return
				}
				success++
			case errors.Is(err, ErrQueueEmpty):
				noTasks++
			default:
				otherErr = err
			}
		}(i)
	}

	close(start)
	wg.Wait()

	if otherErr != nil {
		t.Fatalf("concurrent LeaseTask error: %v", otherErr)
	}
	if success != 1 {
		t.Fatalf("success count = %d, want 1", success)
	}
	if noTasks != 7 {
		t.Fatalf("ErrQueueEmpty count = %d, want 7", noTasks)
	}
}

func TestQueue_EnqueueLeaseRawPayloadRoundTrip(t *testing.T) {
	s := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(s.DB(), "worker-1", []string{"custom"})
	ctx := context.Background()

	rawPayload := []byte(`{"task_spec":{"title":"round trip"},"required_engine":"custom","contract":{"execution_timeout":90000000000,"revision_budget":2,"gate_names":["design","code"],"workspace_mode":"worktree","model":"model"},"workflow":{"process_name":"software-engineering","start_state":"needs_design","target_state":"completed"}}`)
	err := leaser.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     "task-roundtrip",
		RawPayload: rawPayload,
		Priority:   5,
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	lease, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	if string(lease.RawPayload) != string(rawPayload) {
		t.Fatalf("RawPayload = %s, want %s", string(lease.RawPayload), string(rawPayload))
	}
}

func TestQueue_UpdateStatus(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	t.Run("completed", func(t *testing.T) {
		leaser := NewSQLiteTaskLeaser(s.DB(), "worker-complete", []string{"codex", "engine"})
		if err := leaser.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
			TaskID:     "task-complete",
			RawPayload: []byte(`{"task_spec":{"title":"complete me"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
		}); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		lease, err := leaser.LeaseTask(ctx)
		if err != nil {
			t.Fatalf("LeaseTask: %v", err)
		}
		if err := leaser.UpdateStatus(ctx, lease.LeaseToken, queueStatusCompleted); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}

		var status string
		if err := s.DB().QueryRowContext(ctx, `SELECT status FROM task_queue WHERE task_id = ?`, "task-complete").Scan(&status); err != nil {
			t.Fatalf("query completed status: %v", err)
		}
		if status != queueStatusCompleted {
			t.Fatalf("status = %q, want %q", status, queueStatusCompleted)
		}
		assertTerminalQueueColumns(t, s, "task-complete", "worker-complete")
	})

	t.Run("failed", func(t *testing.T) {
		leaser := NewSQLiteTaskLeaser(s.DB(), "worker-fail", []string{"codex", "engine"})
		if err := leaser.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
			TaskID:     "task-fail",
			RawPayload: []byte(`{"task_spec":{"title":"fail me"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
		}); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		lease, err := leaser.LeaseTask(ctx)
		if err != nil {
			t.Fatalf("LeaseTask: %v", err)
		}
		if err := leaser.UpdateStatus(ctx, lease.LeaseToken, queueStatusFailed); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}

		var status string
		if err := s.DB().QueryRowContext(ctx, `SELECT status FROM task_queue WHERE task_id = ?`, "task-fail").Scan(&status); err != nil {
			t.Fatalf("query failed status: %v", err)
		}
		if status != queueStatusFailed {
			t.Fatalf("status = %q, want %q", status, queueStatusFailed)
		}
		assertTerminalQueueColumns(t, s, "task-fail", "worker-fail")
	})

	t.Run("refuses without active row cache", func(t *testing.T) {
		leaser := NewSQLiteTaskLeaser(s.DB(), "worker-fallback", []string{"codex", "engine"})
		if err := leaser.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
			TaskID:     "task-fallback",
			RawPayload: []byte(`{"task_spec":{"title":"fallback me"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
		}); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		lease, err := leaser.LeaseTask(ctx)
		if err != nil {
			t.Fatalf("LeaseTask: %v", err)
		}

		leaser.mu.Lock()
		delete(leaser.activeRows, lease.LeaseToken)
		leaser.mu.Unlock()

		if err := leaser.UpdateStatus(ctx, lease.LeaseToken, queueStatusFailed); !errors.Is(err, ErrQueueLeaseNotFound) {
			t.Fatalf("UpdateStatus fallback: %v", err)
		}

		var status string
		if err := s.DB().QueryRowContext(ctx, `SELECT status FROM task_queue WHERE task_id = ?`, "task-fallback").Scan(&status); err != nil {
			t.Fatalf("query fallback status: %v", err)
		}
		if status != queueStatusLeased {
			t.Fatalf("refusal changed queue status: %q", status)
		}
	})
}

// TestQueue_ProjectRootRouting_CrossRepoRefuses is the acceptance test for the
// worker-drift fix. It reproduces the cross-repo worker-drift failure shape
// end-to-end at the queue layer: enqueue a task targeting
// repo B, lease via a worker bound to repo A, observe ErrQueueEmpty (refusal
// to route) rather than a silent cross-repo lease.
//
// A second worker bound to repo B then leases the task successfully — proving
// the refusal is repo-aware, not a blanket lockout.
func TestQueue_ProjectRootRouting_CrossRepoRefuses(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	const (
		repoA = "/Users/ops/IdeaProjects/weft"
		repoB = "/Users/ops/IdeaProjects/other-repo"
	)

	// Step 1: enqueue a task scoped to repo B. The enqueue path mirrors
	// what daemon_enqueue.go produces when a caller passes
	// Labels["project_root"]=repoB.
	enqueuer := NewSQLiteTaskLeaser(s.DB(), "enqueue-shim", []string{"codex", "engine"})
	if err := enqueuer.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:      "task-repoB",
		RawPayload:  []byte(`{"task_spec":{"title":"belongs in repo B"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
		ProjectRoot: repoB,
	}); err != nil {
		t.Fatalf("Enqueue scoped-to-B: %v", err)
	}

	// Step 2: worker bound to repo A tries to lease. It must refuse with
	// ErrQueueEmpty — the row scoped to repo B is not a candidate. This is
	// the invariant that prevents the cross-repo routing leak.
	workerA := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "worker-A", repoA, []string{"codex", "engine"})
	if _, err := workerA.LeaseTask(ctx); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("worker-A LeaseTask: got err=%v, want ErrQueueEmpty (cross-repo refusal)", err)
	}

	// Step 3: the actionable signal — operator can ask the leaser how
	// many pending rows belong to a different root. This is what the
	// daemon CLI surfaces so the operator sees the mismatch.
	mismatch, err := workerA.PendingMismatchedProjectRoots(ctx)
	if err != nil {
		t.Fatalf("PendingMismatchedProjectRoots: %v", err)
	}
	if mismatch != 1 {
		t.Fatalf("PendingMismatchedProjectRoots = %d, want 1 (the task scoped to repo B)", mismatch)
	}

	// Step 4: row remains pending — refusal did not consume the row.
	// A correctly-bound worker must still be able to lease it.
	var status string
	if err := s.DB().QueryRowContext(ctx, `SELECT status FROM task_queue WHERE task_id = ?`, "task-repoB").Scan(&status); err != nil {
		t.Fatalf("query task-repoB status: %v", err)
	}
	if status != queueStatusPending {
		t.Fatalf("status after refused lease = %q, want %q", status, queueStatusPending)
	}

	workerB := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "worker-B", repoB, []string{"codex", "engine"})
	lease, err := workerB.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("worker-B LeaseTask: %v", err)
	}
	if lease.TaskID != "task-repoB" {
		t.Fatalf("worker-B leased TaskID = %q, want %q", lease.TaskID, "task-repoB")
	}
}

// TestQueue_ProjectRootRouting_UnscopedStillLeasable verifies that legacy
// rows with an empty project_root remain leasable by any worker, so the
// routing filter doesn't strand ad-hoc enqueues that pre-date the column.
func TestQueue_ProjectRootRouting_UnscopedStillLeasable(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	enq := NewSQLiteTaskLeaser(s.DB(), "enqueue-shim", []string{"codex", "engine"})
	if err := enq.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     "task-unscoped",
		RawPayload: []byte(`{"task_spec":{"title":"no project_root"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
		// ProjectRoot intentionally empty — emulates a legacy row.
	}); err != nil {
		t.Fatalf("Enqueue unscoped: %v", err)
	}

	worker := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "worker-anywhere", "/Users/ops/IdeaProjects/weft", []string{"codex", "engine"})
	lease, err := worker.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("worker LeaseTask unscoped: %v", err)
	}
	if lease.TaskID != "task-unscoped" {
		t.Fatalf("leased TaskID = %q, want %q", lease.TaskID, "task-unscoped")
	}
}

// TestQueue_ProjectRootRouting_LeaserWithoutRootLeasesEverything verifies
// the default constructor — used by daemon-enqueue shims that do
// not represent a real worker — still leases every pending row regardless
// of project_root. This keeps the routing change opt-in: the daemon's real
// worker leaser uses NewSQLiteTaskLeaserWithProjectRoot; nothing else has
// to change to preserve correctness.
func TestQueue_ProjectRootRouting_LeaserWithoutRootLeasesEverything(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	enq := NewSQLiteTaskLeaser(s.DB(), "enqueue-shim", []string{"codex", "engine"})
	if err := enq.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:      "task-scoped",
		RawPayload:  []byte(`{"task_spec":{"title":"scoped"},"required_engine":"codex","contract":{"execution_timeout":0,"revision_budget":0,"gate_names":null,"workspace_mode":""}}`),
		ProjectRoot: "/Users/ops/IdeaProjects/other-repo",
	}); err != nil {
		t.Fatalf("Enqueue scoped: %v", err)
	}

	// Default constructor → projectRoot=""; should lease anything.
	any := NewSQLiteTaskLeaser(s.DB(), "worker-any", []string{"codex", "engine"})
	lease, err := any.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("rootless worker LeaseTask: %v", err)
	}
	if lease.TaskID != "task-scoped" {
		t.Fatalf("rootless worker leased %q, want %q", lease.TaskID, "task-scoped")
	}
}

// insertRawQueueRow inserts a queue row DIRECTLY, bypassing SQLiteTaskLeaser.Enqueue
// (and therefore the enqueue-time refusal), so a test can observe what the lease
// predicate does with a row an older binary or a future path wrote. payload is
// stored exactly as given: a BLOB, even when it is valid JSON text.
func insertRawQueueRow(t *testing.T, s *SQLiteStore, id, payload string) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(),
		`INSERT INTO task_queue (id, task_id, task_spec, status, priority, project_root,admission_key,admission_digest,run_id,dispatched_at,placement,run_attempt)
		 VALUES (?, ?, ?, 'pending', 0, '',?,'fixture',?,?,'pool',0)`, id, id, []byte(payload), poolidentity.Key(), poolidentity.Admission().RunID, "2026-10-01T00:00:00.000000000Z"); err != nil {
		t.Fatalf("raw insert %s: %v", id, err)
	}
}

// TestQueue_LeaseSkipsRowsWithEmptyRequiredEngine is the lease-side guarantee:
// a queue row whose payload carries no engine (absent or "") is never handed to
// a worker, even though it is pending and its task is in a work state. A valid
// row alongside it is leased, so the predicate narrows the candidate set rather
// than emptying it.
func TestQueue_LeaseSkipsRowsWithEmptyRequiredEngine(t *testing.T) {
	s := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(s.DB(), "worker-1", []string{"codex", "engine"})
	ctx := context.Background()

	valid := []byte(`{"task_spec":{"title":"lease me"},"required_engine":"codex","contract":{}}`)
	if err := leaser.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task-valid", RawPayload: valid, Priority: 0}); err != nil {
		t.Fatalf("Enqueue valid: %v", err)
	}
	// Deliberately HIGHER priority: priority ordering must not let an
	// unrunnable row win the candidate slot.
	insertRawQueueRow(t, s, "task-absent-engine", `{"task_spec":{"title":"no engine"}}`)
	insertRawQueueRow(t, s, "task-empty-engine", `{"task_spec":{"title":"empty engine"},"required_engine":""}`)

	lease, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	if lease.TaskID != "task-valid" {
		t.Fatalf("leased %q, want task-valid (the only runnable row)", lease.TaskID)
	}

	// The unrunnable rows must never be leased — not on this call, not ever.
	for i := 0; i < 3; i++ {
		if _, err := leaser.LeaseTask(ctx); !errors.Is(err, ErrQueueEmpty) {
			t.Fatalf("subsequent LeaseTask #%d error = %v, want ErrQueueEmpty", i, err)
		}
	}

	for _, id := range []string{"task-absent-engine", "task-empty-engine"} {
		var status string
		if err := s.DB().QueryRowContext(ctx, `SELECT status FROM task_queue WHERE task_id = ?`, id).Scan(&status); err != nil {
			t.Fatalf("query %s: %v", id, err)
		}
		if status != queueStatusPending {
			t.Fatalf("%s status = %q, want %q (the predicate must leave it untouched)", id, status, queueStatusPending)
		}
	}
}

// TestQueue_LeaseRefusesAllEmptyEngineRows covers the queue that holds ONLY
// unrunnable rows: the caller sees ErrQueueEmpty, and the rows stay pending —
// the predicate filters, it does not terminalize or rewrite them.
func TestQueue_LeaseRefusesAllEmptyEngineRows(t *testing.T) {
	s := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(s.DB(), "worker-1", []string{"codex", "engine"})
	ctx := context.Background()

	insertRawQueueRow(t, s, "task-absent-engine", `{"task_spec":{"title":"no engine"}}`)
	insertRawQueueRow(t, s, "task-empty-engine", `{"task_spec":{"title":"empty engine"},"required_engine":""}`)

	for i := 0; i < 2; i++ {
		if _, err := leaser.LeaseTask(ctx); !errors.Is(err, ErrQueueEmpty) {
			t.Fatalf("LeaseTask #%d error = %v, want ErrQueueEmpty", i, err)
		}
	}
	for _, id := range []string{"task-absent-engine", "task-empty-engine"} {
		var status string
		if err := s.DB().QueryRowContext(ctx, `SELECT status FROM task_queue WHERE task_id = ?`, id).Scan(&status); err != nil {
			t.Fatalf("query %s: %v", id, err)
		}
		if status != queueStatusPending {
			t.Fatalf("%s status = %q, want %q", id, status, queueStatusPending)
		}
	}
}
