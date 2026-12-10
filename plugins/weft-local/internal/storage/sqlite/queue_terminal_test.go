package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// auditedPatch is a test-only storage.AuditedTaskLifecycleUpdate built WITHOUT
// a status-history reason, so PauseForEscalation exercises its documented
// queue-only path: a pause that is not audited still terminalizes the row.
type auditedPatch struct {
	status    model.TaskStatus
	clearBy   *string
	audit     storage.TaskLifecycleAudit
	expected  *time.Time
	completed **time.Time
}

func (p auditedPatch) Status() *model.TaskStatus     { return &p.status }
func (p auditedPatch) ClaimedBy() *string            { return p.clearBy }
func (p auditedPatch) AssignedTo() *string           { return nil }
func (p auditedPatch) ClaimedAt() **time.Time        { var n *time.Time; t := &n; return t }
func (p auditedPatch) CompletedAt() **time.Time      { return p.completed }
func (p auditedPatch) ExpectedUpdatedAt() *time.Time { return p.expected }
func (p auditedPatch) LifecycleAudit() storage.TaskLifecycleAudit {
	return p.audit
}

func emptyString() *string { s := ""; return &s }

// TestPauseForEscalationCommitsQueueRowAtomically is the primary guarantee: the
// pause and the queue row's terminal transition land together, preserving the
// lease history and clearing only the lease expiry, without any sweep.
func TestPauseForEscalationCommitsQueueRowAtomically(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "pause project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "pause me"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	setTaskStatusForTest(t, store, task.ID, model.TaskStatusInProgress)
	insertQueueRowForTest(t, store, task.ID, queueStatusLeased)
	fresh, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask for the OCC token: %v", err)
	}

	reason := "worker escalated local queue task"
	result, err := store.PauseForEscalation(ctx, task.ID, auditedPatch{
		status:   model.TaskStatusEscalated,
		clearBy:  emptyString(),
		expected: &fresh.UpdatedAt,
		audit: storage.TaskLifecycleAudit{
			WriteStatusHistory: true, ChangedBy: "worker-1", ChangeReason: &reason,
		},
	}, nil)
	if err != nil {
		t.Fatalf("PauseForEscalation: %v", err)
	}
	if result.Status != model.TaskStatusEscalated {
		t.Fatalf("task status = %q, want %q", result.Status, model.TaskStatusEscalated)
	}
	if result.ClaimedBy != "" {
		t.Fatalf("task claimed_by = %q, want empty after a pause", result.ClaimedBy)
	}
	if got := queueStatusForTask(t, store, task.ID); got != queueStatusFailed {
		t.Fatalf("queue status = %q, want %q — the pause did not terminalize its row", got, queueStatusFailed)
	}
	var leasedAt, leasedBy, expiresAt *string
	if err := store.DB().QueryRow(
		`SELECT leased_at, leased_by, lease_expires_at FROM task_queue WHERE task_id = ?`, task.ID,
	).Scan(&leasedAt, &leasedBy, &expiresAt); err != nil {
		t.Fatalf("read lease columns: %v", err)
	}
	// The pause preserves the lease history (the read must be able to name the
	// last lease holder) and clears only the expired lease itself.
	if leasedAt == nil || leasedBy == nil {
		t.Fatalf("pause cleared the lease history: leased_at=%v leased_by=%v, want both preserved", leasedAt, leasedBy)
	}
	if expiresAt != nil {
		t.Fatalf("lease_expires_at = %q, want NULL after terminalization", *expiresAt)
	}
	assertTerminalQueueColumns(t, store, task.ID, "worker-x")
	var history int
	if err := store.DB().QueryRow(
		`SELECT COUNT(*) FROM task_status_log WHERE task_id = ? AND to_status = ?`, task.ID, string(model.TaskStatusEscalated),
	).Scan(&history); err != nil {
		t.Fatalf("count status history: %v", err)
	}
	if history != 1 {
		t.Fatalf("status history rows for the escalation = %d, want 1", history)
	}
}

// TestPauseForEscalationRollsBackWhenQueueWriteFails is the fault-injection
// arm: if the queue-row update fails inside the transaction, the task pause must
// roll back with it. A partial commit would leave an escalated task whose row is
// still leasable — the exact defect, reintroduced through the new path.
func TestPauseForEscalationRollsBackWhenQueueWriteFails(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "rollback project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "rollback me"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	setTaskStatusForTest(t, store, task.ID, model.TaskStatusInProgress)
	insertQueueRowForTest(t, store, task.ID, queueStatusLeased)

	// Inject the failure inside the transaction: any UPDATE of the queue row
	// raises, so the queue write cannot succeed.
	if _, err := store.DB().Exec(
		`CREATE TRIGGER reject_queue_terminal BEFORE UPDATE ON task_queue
		 BEGIN SELECT RAISE(FAIL, 'injected queue failure'); END`,
	); err != nil {
		t.Fatalf("create fault trigger: %v", err)
	}

	fresh, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask for the OCC token: %v", err)
	}
	reason := "worker escalated local queue task"
	if _, err := store.PauseForEscalation(ctx, task.ID, auditedPatch{
		status:   model.TaskStatusEscalated,
		clearBy:  emptyString(),
		expected: &fresh.UpdatedAt,
		audit: storage.TaskLifecycleAudit{
			WriteStatusHistory: true,
			ChangedBy:          "worker-1",
			ChangeReason:       &reason,
		},
	}, nil); err == nil || !strings.Contains(err.Error(), "injected queue failure") {
		t.Fatalf("PauseForEscalation error = %v, want the injected queue failure", err)
	}

	// The task must be untouched: still in progress, still claimed, no
	// escalation history. Otherwise the crash window survives in the opposite
	// direction (escalated task, leasable row).
	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask after rollback: %v", err)
	}
	if after.Status != model.TaskStatusInProgress {
		t.Fatalf("task status after rollback = %q, want %q", after.Status, model.TaskStatusInProgress)
	}
	if got := queueStatusForTask(t, store, task.ID); got != queueStatusLeased {
		t.Fatalf("queue status after rollback = %q, want %q", got, queueStatusLeased)
	}
	var history int
	if err := store.DB().QueryRow(
		`SELECT COUNT(*) FROM task_status_log WHERE task_id = ?`, task.ID,
	).Scan(&history); err != nil {
		t.Fatalf("count status history: %v", err)
	}
	if history != 0 {
		t.Fatalf("status history rows after rollback = %d, want 0", history)
	}
}

// TestPauseForEscalationWithoutQueueRow proves an absent row is legal: ad-hoc
// and queue-only payloads have no lifecycle row, and a pause must still commit.
// The patch carries no audit reason on purpose — the queue-row transition is
// part of the write whether or not this pause is audited.
func TestPauseForEscalationWithoutQueueRow(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "no queue project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "no row"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	setTaskStatusForTest(t, store, task.ID, model.TaskStatusInProgress)

	fresh, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask for the OCC token: %v", err)
	}
	result, err := store.PauseForEscalation(ctx, task.ID, auditedPatch{
		status:   model.TaskStatusEscalated,
		clearBy:  emptyString(),
		expected: &fresh.UpdatedAt,
	}, nil)
	if err != nil {
		t.Fatalf("PauseForEscalation without a queue row: %v", err)
	}
	if result.Status != model.TaskStatusEscalated {
		t.Fatalf("task status = %q, want %q", result.Status, model.TaskStatusEscalated)
	}
}

// TestPauseForEscalationRejectsUnauditedPatch pins the refusal contract before
// any mutation.
func TestPauseForEscalationRejectsUnauditedPatch(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "unaudited project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "unaudited"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// A valid OCC token, so the refusal can only come from the audit contract:
	// status history is requested with no actor and no reason.
	_, err = store.PauseForEscalation(ctx, task.ID, auditedPatch{
		status:   model.TaskStatusEscalated,
		clearBy:  emptyString(),
		expected: &task.UpdatedAt,
		audit:    storage.TaskLifecycleAudit{WriteStatusHistory: true},
	}, nil)
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("PauseForEscalation error = %v, want model.ErrInvalid", err)
	}
	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != model.TaskStatusTodo {
		t.Fatalf("task status = %q, want unchanged %q", after.Status, model.TaskStatusTodo)
	}
}

// TestUpdateStatusForgetsRowTerminalizedByPause pins the leaser's in-memory
// row tracking against the atomic pause. The pause terminalizes the leased row
// in the same transaction as the task write, so the worker's follow-up sweep
// finds no leased row and reports ErrQueueLeaseExpired. The row is no longer
// this leaser's either way, so its tracking entry must be dropped; otherwise
// every escalation leaks one entry for the life of the process.
func TestUpdateStatusForgetsRowTerminalizedByPause(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	taskID := seedReapTask(t, store, model.TaskStatusInProgress, queueStatusPending)
	leaser := NewSQLiteTaskLeaser(store.DB(), "worker-1", []string{"codex", "engine"})
	lease, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	if lease.TaskID != taskID {
		t.Fatalf("leased %q, want %q", lease.TaskID, taskID)
	}

	fresh, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask for the OCC token: %v", err)
	}
	if _, err := store.PauseForEscalation(ctx, taskID, auditedPatch{
		status:   model.TaskStatusEscalated,
		clearBy:  emptyString(),
		expected: &fresh.UpdatedAt,
	}, nil); err != nil {
		t.Fatalf("PauseForEscalation: %v", err)
	}

	if err := leaser.UpdateStatus(ctx, lease.LeaseToken, queueStatusFailed); !errors.Is(err, ErrQueueLeaseExpired) {
		t.Fatalf("UpdateStatus after the atomic pause = %v, want ErrQueueLeaseExpired", err)
	}
	leaser.mu.Lock()
	tracked := len(leaser.activeRows)
	leaser.mu.Unlock()
	if tracked != 0 {
		t.Fatalf("leaser still tracks %d row(s) after the sweep found the row terminal; want 0", tracked)
	}
}

// TestPauseForEscalationSurvivesForeignWriterAfterRead pins the pause against a
// second process writing the same database. Each plugin process holds its own
// connection, and in WAL mode a transaction that reads before it writes cannot
// upgrade to a writer once another connection has committed after its read:
// SQLite fails the upgrade with SQLITE_BUSY_SNAPSHOT at once, and busy_timeout
// does not retry it. A failed pause fails the worker's escalation, so the pause
// must hold the write lock before it reads anything.
//
// The foreign writer uses busy_timeout=0, so its outcome is decided without
// waiting: it succeeds only if the pause has not taken the write lock yet.
func TestPauseForEscalationSurvivesForeignWriterAfterRead(t *testing.T) {
	t.Run("with queue row", func(t *testing.T) { pauseWithForeignWriterAfterRead(t, queueStatusLeased) })
	// With no queue row the first UPDATE matches nothing, but it must still take
	// the write lock.
	t.Run("without queue row", func(t *testing.T) { pauseWithForeignWriterAfterRead(t, "") })
}

func pauseWithForeignWriterAfterRead(t *testing.T, queueStatus string) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "shared.db")
	store, err := New(path, dir, false)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	other, err := New(path, dir, false)
	if err != nil {
		t.Fatalf("open second store on the same file: %v", err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := other.DB().ExecContext(ctx, `PRAGMA busy_timeout=0`); err != nil {
		t.Fatalf("set foreign writer busy timeout: %v", err)
	}

	taskID := seedReapTask(t, store, model.TaskStatusInProgress, queueStatus)
	bystanderID := seedReapTask(t, store, model.TaskStatusTodo, "")
	fresh, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask for the OCC token: %v", err)
	}

	var foreignErr error
	pauseForEscalationAfterRead = func() {
		_, foreignErr = other.DB().ExecContext(ctx,
			`UPDATE tasks SET title = 'written by another process' WHERE id = ?`, bystanderID)
	}
	t.Cleanup(func() { pauseForEscalationAfterRead = nil })

	reason := "worker escalated local queue task"
	_, err = store.PauseForEscalation(ctx, taskID, auditedPatch{
		status:   model.TaskStatusEscalated,
		clearBy:  emptyString(),
		expected: &fresh.UpdatedAt,
		audit: storage.TaskLifecycleAudit{
			WriteStatusHistory: true,
			ChangedBy:          "worker-1",
			ChangeReason:       &reason,
		},
	}, nil)
	t.Logf("foreign writer after the pause's read: err=%v", foreignErr)
	if err != nil {
		t.Fatalf("PauseForEscalation with a foreign writer after its read = %v, want success (the pause must take the write lock before reading)", err)
	}
	if queueStatus != "" {
		if got := queueStatusForTask(t, store, taskID); got != queueStatusFailed {
			t.Fatalf("queue status = %q, want %q", got, queueStatusFailed)
		}
	}
}

// TestPauseForEscalationReceiptReflectsHistoryWrite pins the receipt to what was
// written: an unaudited pause commits no status-history row, so its receipt must
// read false, and an audited one must read true.
func TestPauseForEscalationReceiptReflectsHistoryWrite(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write bool
	}{{"unaudited", false}, {"audited", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := newTestStore(t)
			project, err := store.CreateProject(ctx, model.CreateProject{Name: "receipt project"})
			if err != nil {
				t.Fatalf("CreateProject: %v", err)
			}
			task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "receipt"})
			if err != nil {
				t.Fatalf("CreateTask: %v", err)
			}
			reason := "receipt check"
			recorded := !tc.write // start at the wrong value so a missed write is visible
			audit := storage.TaskLifecycleAudit{StatusHistoryRecorded: &recorded}
			if tc.write {
				audit.WriteStatusHistory, audit.ChangedBy, audit.ChangeReason = true, "worker-1", &reason
			}
			if _, err := store.PauseForEscalation(ctx, task.ID, auditedPatch{
				status: model.TaskStatusEscalated, clearBy: emptyString(), expected: &task.UpdatedAt, audit: audit,
			}, nil); err != nil {
				t.Fatalf("PauseForEscalation: %v", err)
			}
			var history int
			if err := store.DB().QueryRow(
				`SELECT COUNT(*) FROM task_status_log WHERE task_id = ?`, task.ID,
			).Scan(&history); err != nil {
				t.Fatalf("count status history: %v", err)
			}
			if recorded != tc.write || (history == 1) != tc.write {
				t.Fatalf("receipt = %v with %d history rows, want receipt %v", recorded, history, tc.write)
			}
		})
	}
}
