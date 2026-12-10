package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/model"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestOutboxDeliveryForeignWriterAfterRead(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "shared.db")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	other, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	outbox, ok := any(s).(storage.EscalationOutboxStore)
	if !ok {
		t.Fatal("store lacks serialized outbox delivery")
	}
	if _, err = s.DB().Exec(`INSERT INTO pending_escalations VALUES('pause','task','/repo',1,'{}','2026-10-01T00:00:00.000000000Z',NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err = other.DB().Exec(`PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	var foreignErr error
	err = outbox.DeliverPendingEscalation(context.Background(), "pause", func(storage.PendingEscalation) error {
		// Delivery has read its row. A writer on another connection must be
		// excluded now, or its commit invalidates the first connection's snapshot.
		_, foreignErr = other.DB().Exec(`INSERT INTO _weft_meta(key,value) VALUES('foreign_delivery_probe','committed')`)
		return nil
	})
	if err != nil {
		t.Fatalf("delivery failed after foreign write attempt: %v", err)
	}
	if foreignErr == nil || !strings.Contains(foreignErr.Error(), "SQLITE_BUSY") {
		t.Fatalf("foreign writer escaped delivery write lock: %v", foreignErr)
	}
	if _, err = other.DB().Exec(`INSERT INTO _weft_meta(key,value) VALUES('foreign_delivery_probe','committed')`); err != nil {
		t.Fatalf("foreign writer cannot commit after delivery: %v", err)
	}
	calls := 0
	if err = outbox.DeliverPendingEscalation(context.Background(), "pause", func(storage.PendingEscalation) error { calls++; return nil }); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("consumed intent was delivered again")
	}
}

func TestOutboxDeliveryFailureRetainsIntent(t *testing.T) {
	s := newTestStore(t)
	outbox, ok := any(s).(storage.EscalationOutboxStore)
	if !ok {
		t.Fatal("store lacks serialized outbox delivery")
	}
	if _, err := s.DB().Exec(`INSERT INTO pending_escalations VALUES('pause','task','/repo',1,'{}','2026-10-01T00:00:00.000000000Z',NULL)`); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("delivery interrupted")
	if err := outbox.DeliverPendingEscalation(context.Background(), "pause", func(storage.PendingEscalation) error { return injected }); !errors.Is(err, injected) {
		t.Fatalf("delivery error = %v", err)
	}
	pending, err := outbox.ListPendingEscalations(context.Background(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("delivery failure retained %d intents, want 1", len(pending))
	}
}

func TestOutboxInsertRollbackIncludesQueue(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	taskID := seedReapTask(t, s, model.TaskStatusInProgress, queueStatusLeased)
	before, err := s.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`CREATE TRIGGER reject_outbox BEFORE INSERT ON pending_escalations BEGIN SELECT RAISE(ABORT,'outbox unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	reason := "worker escalated local queue task"
	patch := auditedPatch{status: model.TaskStatusEscalated, clearBy: emptyString(), expected: &before.UpdatedAt, audit: storage.TaskLifecycleAudit{WriteStatusHistory: true, ChangedBy: "worker", ChangeReason: &reason}}
	pending := &storage.PendingEscalation{PauseID: "pause", TaskID: taskID, ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: []byte(`{}`), CreatedAt: time.Now()}
	if _, err = s.PauseForEscalation(ctx, taskID, patch, pending); err == nil || !strings.Contains(err.Error(), "outbox unavailable") {
		t.Fatalf("missing insert failure: %v", err)
	}
	after, err := s.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("outbox failure changed task")
	}
	if got := queueStatusForTask(t, s, taskID); got != queueStatusLeased {
		t.Fatalf("outbox failure changed queue to %s", got)
	}
	var n int
	if err = s.DB().QueryRow(`SELECT COUNT(*) FROM task_status_log WHERE task_id=? AND to_status='escalated'`, taskID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("outbox failure committed %d audit rows", n)
	}
}
