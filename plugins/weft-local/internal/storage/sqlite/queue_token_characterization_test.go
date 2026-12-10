package sqlite

import (
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestQueueTaskTokenCharacterization(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "worker", []string{"codex", "engine"})
	ctx := t.Context()
	for range 2 {
		if err := l.Enqueue(ctx, QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "same-task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := l.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := l.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.RowID == second.RowID || first.LeaseToken != first.RowID || second.LeaseToken != second.RowID || first.LeaseToken == second.LeaseToken || first.RowID == first.TaskID {
		t.Fatalf("row UUID token conversion incomplete: first=%+v second=%+v", first, second)
	}
	l.mu.Lock()
	cached := l.activeRows[second.LeaseToken]
	l.mu.Unlock()
	if reason, err := l.CheckLease(ctx, first.RowID); err != nil || reason != "" {
		t.Fatalf("live row authority changed: %s %v", reason, err)
	}
	if reason, err := NewSQLiteTaskLeaser(s.DB(), "foreign", []string{"codex", "engine"}).CheckLease(ctx, first.RowID); err != nil || reason != executor.LeaseLossOwnerMismatch {
		t.Fatalf("foreign row authority changed: %s %v", reason, err)
	}
	if cached != second.LeaseGeneration {
		t.Fatalf("cache must hold exact generation by row token: %q", cached)
	}
	if err := l.UpdateStatus(ctx, second.LeaseToken, queueStatusCompleted); err != nil {
		t.Fatal(err)
	}
	read := func(row string) string {
		t.Helper()
		var status string
		if err := s.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, row).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	if read(first.RowID) != queueStatusLeased || read(second.RowID) != queueStatusCompleted {
		t.Fatal("cached status update targeted wrong row")
	}
	if reason, err := l.CheckLease(ctx, second.RowID); err != nil || reason != executor.LeaseLossNotFound {
		t.Fatalf("terminal row regained authority: %s %v", reason, err)
	}
	// No task-ID fallback may sweep another grant.
	if err := l.UpdateStatus(ctx, "same-task", queueStatusFailed); err == nil {
		t.Fatal(err)
	}
	if read(first.RowID) != queueStatusLeased || read(second.RowID) != queueStatusCompleted {
		t.Fatal("task-ID fallback changed another grant")
	}
}
