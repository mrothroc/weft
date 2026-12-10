package sqlite

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// captureHandler records every record written through a Logger so a test can
// assert the structured refusal line field by field.
type captureHandler struct {
	mu      sync.Mutex
	records []capturedRecord
}

type capturedRecord struct {
	message string
	attrs   map[string]string
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	rec := capturedRecord{message: r.Message, attrs: map[string]string{}}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.String()
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, rec)
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureHandler) snapshot() []capturedRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]capturedRecord(nil), h.records...)
}

// seedReapTask creates a project and a task in the given status, plus a queue
// row for it in the given queue status. It returns the task id.
func seedReapTask(t *testing.T, store *SQLiteStore, status model.TaskStatus, queueStatus string) string {
	t.Helper()
	taskID, _ := seedReapTaskInProject(t, store, "reap project", status, queueStatus)
	return taskID
}

// seedReapTaskInProject is seedReapTask with an explicit project, so multiple
// fixtures can share one project.
func seedReapTaskInProject(t *testing.T, store *SQLiteStore, projectName string, status model.TaskStatus, queueStatus string) (string, string) {
	t.Helper()
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: projectName})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	// CreateTask only accepts authorable statuses; the lifecycle store writes
	// any status the model declares, so the fixture goes through it directly.
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "reap task"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	setTaskStatusForTest(t, store, task.ID, status)
	if queueStatus != "" {
		insertQueueRowForTest(t, store, task.ID, queueStatus)
	}
	return task.ID, project.ID
}

// insertQueueRowForTest writes one task_queue row directly so a fixture can
// choose the queue status. The lease timestamp is already in the past, which is
// the expired-lease shape the reclaim branch selects.
func insertQueueRowForTest(t *testing.T, store *SQLiteStore, taskID, queueStatus string) {
	t.Helper()
	if _, err := store.DB().ExecContext(context.Background(),
		`INSERT INTO task_queue (id, task_id, task_spec, status, priority, leased_at, leased_by, lease_expires_at,admission_key,admission_digest,run_id,dispatched_at,placement,run_attempt)
		 VALUES (?, ?, ?, ?, 0, datetime('now','-1 hour'), 'worker-x', datetime('now','-1 hour'),?,'fixture',?,?,'pool',0)`,
		"queue-"+taskID, taskID, []byte(`{"prompt":"x","required_engine":"codex"}`), queueStatus, poolidentity.Key(), poolidentity.Admission().RunID, "2026-10-01T00:00:00.000000000Z",
	); err != nil {
		t.Fatalf("insert queue row: %v", err)
	}
}

// setTaskStatusForTest writes a task's status the way the lifecycle store does,
// so the table's targeted CHECK constraints stay satisfied: claimed needs a
// claimant, in_progress needs claimed_by, and completed needs completed_at with
// the claim cleared. Lifecycle timestamps go through core/timefmt (never
// RFC3339Nano): the column is read back by a parser that requires the
// nine-fraction-digit UTC form.
func setTaskStatusForTest(t *testing.T, store *SQLiteStore, taskID string, status model.TaskStatus) {
	t.Helper()
	claimedBy := ""
	var claimedAt, completedAt any
	switch status {
	case model.TaskStatusClaimed:
		claimedBy = "worker-x"
		claimedAt = timefmt.Format(time.Now().UTC())
	case model.TaskStatusInProgress:
		claimedBy = "worker-x"
	case model.TaskStatusCompleted:
		completedAt = timefmt.Format(time.Now().UTC())
	}
	if _, err := store.DB().ExecContext(context.Background(),
		`UPDATE tasks SET status = ?, claimed_by = ?, claimed_at = ?, completed_at = ? WHERE id = ?`,
		string(status), claimedBy, claimedAt, completedAt, taskID,
	); err != nil {
		t.Fatalf("set task status %q: %v", status, err)
	}
}

func queueStatusForTask(t *testing.T, store *SQLiteStore, taskID string) string {
	t.Helper()
	var status string
	if err := store.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id = ?`, taskID).Scan(&status); err != nil {
		t.Fatalf("read queue status for %s: %v", taskID, err)
	}
	return status
}

// assertTerminalQueueColumns pins the terminal-row contract the queue read
// depends on: a terminal transition records when the dispatch ended, keeps the
// LAST lease holder and the time it was leased, and clears only the lease
// expiry (the lease is over, and nothing consults it for a terminal row).
func assertTerminalQueueColumns(t *testing.T, store *SQLiteStore, taskID, wantHolder string) {
	t.Helper()
	var leasedBy, leasedAt, terminalAt, expiresAt *string
	if err := store.DB().QueryRow(
		`SELECT leased_by, leased_at, terminal_at, lease_expires_at FROM task_queue WHERE task_id = ?`, taskID,
	).Scan(&leasedBy, &leasedAt, &terminalAt, &expiresAt); err != nil {
		t.Fatalf("read terminal queue columns: %v", err)
	}
	if leasedBy == nil || *leasedBy != wantHolder {
		t.Fatalf("terminal row leased_by = %v, want the last lease holder %q", leasedBy, wantHolder)
	}
	if leasedAt == nil {
		t.Fatal("terminal row lost leased_at")
	}
	if terminalAt == nil {
		t.Fatal("terminal row recorded no terminal_at")
	}
	if expiresAt != nil {
		t.Fatalf("terminal row kept lease_expires_at = %q, want NULL (the lease is over)", *expiresAt)
	}
}

func newReapLeaser(t *testing.T, s *SQLiteStore) (*SQLiteTaskLeaser, *captureHandler) {
	t.Helper()
	capture := &captureHandler{}
	leaser := NewSQLiteTaskLeaser(s.DB(), "worker-1", []string{"codex", "engine"})
	leaser.logger = slog.New(capture)
	return leaser, capture
}

// TestQueue_LeaseRefusesTaskOutsideWorkStates is the defence-in-depth guard: a
// pending or expired-leased row whose task has left the work states must never
// be handed out again; it is terminalized and reported, and the lease continues
// to the next eligible candidate.
func TestQueue_LeaseRefusesTaskOutsideWorkStates(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name        string
		queueStatus string
	}{
		{name: "pending", queueStatus: queueStatusPending},
		{name: "expired lease", queueStatus: queueStatusLeased},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			leaser, capture := newReapLeaser(t, store)

			// An escalated task with a still-queued row: the crash shape.
			stale, projectID := seedReapTaskInProject(t, store, "reap project", model.TaskStatusEscalated, tc.queueStatus)
			// And a legitimate pending candidate behind it.
			good, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "eligible"})
			if err != nil {
				t.Fatalf("CreateTask eligible: %v", err)
			}
			enqueueForTest(t, leaser, good.ID, 0)

			lease, err := leaser.LeaseTask(ctx)
			if err != nil {
				t.Fatalf("LeaseTask: %v", err)
			}
			if lease.TaskID != good.ID {
				t.Fatalf("LeaseTask handed out %q, want the eligible task %q", lease.TaskID, good.ID)
			}
			if got := queueStatusForTask(t, store, stale); got != queueStatusFailed {
				t.Fatalf("refused row status = %q, want %q", got, queueStatusFailed)
			}
			assertTerminalQueueColumns(t, store, stale, "worker-x")
			assertRefusalLogged(t, capture, stale, string(model.TaskStatusEscalated), "queue-"+stale)
		})
	}
}

// TestQueue_LeaseRefusesTaskOutsideWorkStatesEmptyResult proves the refusal is
// not merely a reorder: with no other candidate the reap leaves nothing to lease
// and the caller sees ErrQueueEmpty, never the stale row.
func TestQueue_LeaseRefusesTaskOutsideWorkStatesEmptyResult(t *testing.T) {
	store := newTestStore(t)
	leaser, capture := newReapLeaser(t, store)
	stale := seedReapTask(t, store, model.TaskStatusEscalated, queueStatusPending)

	lease, err := leaser.LeaseTask(context.Background())
	if !errors.Is(err, ErrQueueEmpty) {
		if err != nil {
			t.Fatalf("LeaseTask error = %v, want ErrQueueEmpty", err)
		}
		t.Fatalf("LeaseTask handed out %q, want ErrQueueEmpty", lease.TaskID)
	}
	if got := queueStatusForTask(t, store, stale); got != queueStatusFailed {
		t.Fatalf("refused row status = %q, want %q", got, queueStatusFailed)
	}
	assertRefusalLogged(t, capture, stale, string(model.TaskStatusEscalated), "queue-"+stale)
}

// TestQueue_LeaseSkipsMerelyBlockedRowAndKeepsItPending is the strand guard: a
// task enqueued at todo, blocked before its first lease, and later unblocked
// through an ordinary status transition must still run. Nothing re-enqueues on
// the unblock, so terminalizing the row here would lose the work silently.
// The row is therefore left PENDING, never leased while blocked, never reported
// as a refusal, and leased exactly once after the task returns to a work state.
func TestQueue_LeaseSkipsMerelyBlockedRowAndKeepsItPending(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	leaser, capture := newReapLeaser(t, store)
	taskID := seedReapTask(t, store, model.TaskStatusBlocked, queueStatusPending)

	// The lease attempt while blocked: refused, but as a SKIP, not a refusal.
	if _, err := leaser.LeaseTask(ctx); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("LeaseTask while blocked error = %v, want ErrQueueEmpty", err)
	}
	if got := queueStatusForTask(t, store, taskID); got != queueStatusPending {
		t.Fatalf("blocked row status after a lease attempt = %q, want %q — the row was terminalized and the task can never run", got, queueStatusPending)
	}
	if records := capture.snapshot(); len(records) != 0 {
		t.Fatalf("a merely blocked task was reported as a refusal: %+v", records)
	}

	// The unblock: an ordinary status write back into a work state. It does not
	// enqueue anything.
	setTaskStatusForTest(t, store, taskID, model.TaskStatusTodo)

	lease, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("LeaseTask after unblock: %v", err)
	}
	if lease.TaskID != taskID {
		t.Fatalf("LeaseTask handed out %q, want the unblocked task %q", lease.TaskID, taskID)
	}

	// Exactly once: the row is now leased and unexpired, so nothing else can
	// pick it up, and the task id was handed out a single time in this sequence.
	if _, err := leaser.LeaseTask(ctx); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("second LeaseTask error = %v, want ErrQueueEmpty", err)
	}
	if got := queueStatusForTask(t, store, taskID); got != queueStatusLeased {
		t.Fatalf("queue status after the unblocked lease = %q, want %q", got, queueStatusLeased)
	}
	if records := capture.snapshot(); len(records) != 0 {
		t.Fatalf("the unblocked task was reported as a refusal: %+v", records)
	}
}

// TestQueue_LeaseAllowsEveryWorkStateStatus pins the allowlist: each status in
// it is leasable, so the defence cannot silently starve ordinary work.
func TestQueue_LeaseAllowsEveryWorkStateStatus(t *testing.T) {
	for _, status := range workStateAllowlist {
		t.Run(string(status), func(t *testing.T) {
			store := newTestStore(t)
			leaser, capture := newReapLeaser(t, store)
			taskID := seedReapTask(t, store, status, queueStatusPending)

			lease, err := leaser.LeaseTask(context.Background())
			if err != nil {
				t.Fatalf("LeaseTask for status %q: %v", status, err)
			}
			if lease.TaskID != taskID {
				t.Fatalf("LeaseTask handed out %q, want %q", lease.TaskID, taskID)
			}
			if got := queueStatusForTask(t, store, taskID); got != queueStatusLeased {
				t.Fatalf("queue status = %q, want %q", got, queueStatusLeased)
			}
			if len(capture.snapshot()) != 0 {
				t.Fatalf("a leasable status was reported as refused: %+v", capture.snapshot())
			}
		})
	}
}

// TestQueue_LeaseRefusesUnknownTaskStatus fails CLOSED: a status this binary
// does not recognise is never treated as work.
func TestQueue_LeaseRefusesUnknownTaskStatus(t *testing.T) {
	store := newTestStore(t)
	leaser, capture := newReapLeaser(t, store)
	taskID := seedReapTask(t, store, model.TaskStatusTodo, queueStatusPending)
	if _, err := store.DB().Exec(`UPDATE tasks SET status = 'some_future_status' WHERE id = ?`, taskID); err != nil {
		t.Fatalf("write unknown status: %v", err)
	}

	if _, err := leaser.LeaseTask(context.Background()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("LeaseTask error = %v, want ErrQueueEmpty for an unknown task status", err)
	}
	if got := queueStatusForTask(t, store, taskID); got != queueStatusFailed {
		t.Fatalf("refused row status = %q, want %q", got, queueStatusFailed)
	}
	assertRefusalLogged(t, capture, taskID, "some_future_status", "queue-"+taskID)
}

// TestQueue_LeaseQueueOnlyRowStillLeases proves the defence does not consult
// absent task rows: ad-hoc and queue-only payloads have no lifecycle row and
// must lease exactly as before.
func TestQueue_LeaseQueueOnlyRowStillLeases(t *testing.T) {
	store := newTestStore(t)
	leaser, capture := newReapLeaser(t, store)
	if err := leaser.Enqueue(context.Background(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     "queue-only-task",
		RawPayload: []byte(`{"prompt":"ad-hoc","required_engine":"codex"}`),
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	lease, err := leaser.LeaseTask(context.Background())
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	if lease.TaskID != "queue-only-task" {
		t.Fatalf("LeaseTask handed out %q, want the queue-only row", lease.TaskID)
	}
	if len(capture.snapshot()) != 0 {
		t.Fatalf("queue-only row was reported as refused: %+v", capture.snapshot())
	}
}

// TestQueue_LeaseReissuesExpiredRowForInProgressTask pins crash recovery: an
// expired lease on an in-progress task is ordinary worker-crash recovery, so the
// row must be re-issued, not reaped.
func TestQueue_LeaseReissuesExpiredRowForInProgressTask(t *testing.T) {
	store := newTestStore(t)
	leaser, capture := newReapLeaser(t, store)
	taskID := seedReapTask(t, store, model.TaskStatusInProgress, queueStatusLeased)

	lease, err := leaser.LeaseTask(context.Background())
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	if lease.TaskID != taskID {
		t.Fatalf("LeaseTask handed out %q, want the crashed worker's task %q", lease.TaskID, taskID)
	}
	if got := queueStatusForTask(t, store, taskID); got != queueStatusLeased {
		t.Fatalf("queue status = %q, want %q", got, queueStatusLeased)
	}
	if len(capture.snapshot()) != 0 {
		t.Fatalf("crash recovery reported a refusal: %+v", capture.snapshot())
	}
}

// TestQueue_ReapRespectsProjectRootFilter proves the reap is scoped to the
// leaser's own project_root: a row belonging to another root's worker is never
// failed by this leaser, even when its task has left the work states.
func TestQueue_ReapRespectsProjectRootFilter(t *testing.T) {
	store := newTestStore(t)
	capture := &captureHandler{}
	leaser := NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "worker-1", "/root/mine", []string{"codex", "engine"})
	leaser.logger = slog.New(capture)

	other := seedReapTask(t, store, model.TaskStatusEscalated, queueStatusPending)
	if _, err := store.DB().Exec(`UPDATE task_queue SET project_root = '/root/other' WHERE task_id = ?`, other); err != nil {
		t.Fatalf("scope row to another root: %v", err)
	}

	if _, err := leaser.LeaseTask(context.Background()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("LeaseTask error = %v, want ErrQueueEmpty", err)
	}
	if got := queueStatusForTask(t, store, other); got != queueStatusPending {
		t.Fatalf("another root's row was terminalized: status = %q, want %q", got, queueStatusPending)
	}
	if len(capture.snapshot()) != 0 {
		t.Fatalf("another root's row was reported as refused: %+v", capture.snapshot())
	}
}

// TestQueue_LeaseLeavesLiveLeaseOfFinishedTaskAlone pins the reap window: a row
// that is LIVE-leased (unexpired) is not a lease candidate, so a task finishing
// under it — exactly the window between a worker's Complete commit and its
// queue sweep — must not be reaped. The row stays leased, no refusal is logged,
// and the owning worker's own UpdateStatus still succeeds.
func TestQueue_LeaseLeavesLiveLeaseOfFinishedTaskAlone(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "live lease project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "finishing"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	setTaskStatusForTest(t, store, task.ID, model.TaskStatusInProgress)

	owner, ownerCapture := newReapLeaser(t, store)
	if err := owner.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     task.ID,
		RawPayload: []byte(`{"prompt":"finishing","required_engine":"codex"}`),
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	lease, err := owner.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("owner LeaseTask: %v", err)
	}

	// The worker's own Complete commits the task, and its queue sweep has not
	// run yet. A concurrent leaser must not steal the row from under it.
	setTaskStatusForTest(t, store, task.ID, model.TaskStatusCompleted)

	other, otherCapture := newReapLeaser(t, store)
	if _, err := other.LeaseTask(ctx); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("concurrent LeaseTask error = %v, want ErrQueueEmpty for a live row", err)
	}
	if got := queueStatusForTask(t, store, task.ID); got != queueStatusLeased {
		t.Fatalf("live row status = %q, want %q — a running row was reaped", got, queueStatusLeased)
	}
	if len(otherCapture.snapshot()) != 0 {
		t.Fatalf("concurrent leaser logged a refusal for a live row: %+v", otherCapture.snapshot())
	}
	if len(ownerCapture.snapshot()) != 0 {
		t.Fatalf("owner leaser logged a refusal for its own live row: %+v", ownerCapture.snapshot())
	}

	// And the owner can still terminalize its own row.
	if err := owner.UpdateStatus(ctx, lease.LeaseToken, queueStatusCompleted); err != nil {
		t.Fatalf("owner UpdateStatus(completed): %v", err)
	}
	if got := queueStatusForTask(t, store, task.ID); got != queueStatusCompleted {
		t.Fatalf("row status after the owner's sweep = %q, want %q", got, queueStatusCompleted)
	}
}

func assertRefusalLogged(t *testing.T, capture *captureHandler, taskID, taskStatus, queueRowID string) {
	t.Helper()
	records := capture.snapshot()
	if len(records) != 1 {
		t.Fatalf("refusal log records = %d, want exactly 1: %+v", len(records), records)
	}
	attrs := records[0].attrs
	want := map[string]string{
		"reason":      leaseRefusedReasonNotInWorkState,
		"task_id":     taskID,
		"task_status": taskStatus,
	}
	// The row id is the lease token: the line carries its public fingerprint
	// and never the row id itself.
	if attrs["lease_id"] == "" || attrs["lease_id"] == queueRowID {
		t.Errorf("refusal log lease_id = %q, want the public fingerprint (all attrs: %v)", attrs["lease_id"], attrs)
	}
	for key, value := range attrs {
		if strings.Contains(value, queueRowID) {
			t.Errorf("refusal log %s carries the queue row id %q (the lease token)", key, queueRowID)
		}
	}
	for key, value := range want {
		if attrs[key] != value {
			t.Errorf("refusal log %s = %q, want %q (all attrs: %v)", key, attrs[key], value, attrs)
		}
	}
	if !strings.Contains(records[0].message, "refused") {
		t.Errorf("refusal log message = %q, want it to describe a refusal", records[0].message)
	}
}

func enqueueForTest(t *testing.T, leaser *SQLiteTaskLeaser, taskID string, priority int) {
	t.Helper()
	if err := leaser.Enqueue(context.Background(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     taskID,
		RawPayload: []byte(`{"prompt":"eligible","required_engine":"codex"}`),
		Priority:   priority,
	}); err != nil {
		t.Fatalf("Enqueue %s: %v", taskID, err)
	}
}

func TestQueue_ExpiredManagedCancellationRetainsCustody(t *testing.T) {
	store := newTestStore(t)
	task := seedReapTask(t, store, model.TaskStatusInProgress, "")
	leaser, _ := newReapLeaser(t, store)
	leaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
	enqueueForTest(t, leaser, task, 0)
	original, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	setTaskStatusForTest(t, store, task, model.TaskStatusCancelled)
	leaser.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	next, err := leaser.LeaseTask(t.Context())
	assertEffectExpiryHeld(t, store, original, next, err)
	if status := queueStatusForTask(t, store, task); status != queueStatusLeased {
		t.Fatalf("cancellation did not retain the original queue row: %s", status)
	}
}

func TestQueue_ExpiredUnknownDeliveryPreservesRecordedOutcome(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusCancelled, model.TaskStatusEscalated} {
		t.Run(string(status), func(t *testing.T) {
			store := newTestStore(t)
			task := seedReapTask(t, store, model.TaskStatusInProgress, "")
			leaser, _ := newReapLeaser(t, store)
			configureEffectExpiryControl(leaser, true)
			enqueueForTest(t, leaser, task, 0)
			lease, err := leaser.LeaseTask(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			setTaskStatusForTest(t, store, task, status)
			before, err := store.GetTask(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			// Model an acknowledgment lost after the task write: neither Ack nor Nack.
			if got := queueStatusForTask(t, store, task); got != queueStatusLeased {
				t.Fatalf("row before expiry=%s", got)
			}
			leaser.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
			for i := 0; i < 2; i++ {
				if _, err := leaser.LeaseTask(context.Background()); !errors.Is(err, ErrQueueEmpty) {
					t.Fatalf("recorded outcome reissued: %v", err)
				}
			}
			if got := queueStatusForTask(t, store, task); got != queueStatusFailed {
				t.Fatalf("expired recorded row not terminal: %s", got)
			}
			assertTerminalQueueColumns(t, store, task, "worker-1")
			after, err := store.GetTask(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("recorded task outcome changed: before=%+v after=%+v", before, after)
			}
			var attempts int
			if err := store.DB().QueryRow(`SELECT run_attempt FROM task_queue WHERE id=?`, lease.RowID).Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 {
				t.Fatalf("recorded attempt rerun: %d", attempts)
			}
		})
	}
}
