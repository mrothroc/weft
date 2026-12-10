package sqlite

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestListStatusTransitionsDescendingIsExactReverseForTiedTimestamp(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Status Log Reverse"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "audit target"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	for _, reason := range []string{"first", "second", "third"} {
		if _, err := store.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID: task.ID, FromStatus: "todo", ToStatus: "claimed", ChangedBy: "agent", Reason: reason,
		}); err != nil {
			t.Fatalf("CreateStatusTransition(%q): %v", reason, err)
		}
	}
	setTiedTimestamp(t, ctx, store, "task_status_log", "changed_at")

	ascending, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions ascending: %v", err)
	}
	descending, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID, Descending: true})
	if err != nil {
		t.Fatalf("ListStatusTransitions descending: %v", err)
	}

	// Compare on Reason rather than ID: the reasons encode insertion order in
	// readable form, so a failure names WHICH row moved. Generated IDs are
	// random hex and a failure message full of them reads as noise.
	ascendingReasons := make([]string, len(ascending))
	for i := range ascending {
		ascendingReasons[i] = ascending[i].Reason
	}
	wantDescendingReasons := make([]string, len(ascending))
	for i := range ascending {
		wantDescendingReasons[len(ascending)-1-i] = ascending[i].Reason
	}
	gotDescendingReasons := make([]string, len(descending))
	for i := range descending {
		gotDescendingReasons[i] = descending[i].Reason
	}
	if !reflect.DeepEqual(ascendingReasons, []string{"first", "second", "third"}) {
		t.Fatalf("ascending reasons = %v, want [first second third]", ascendingReasons)
	}
	if !reflect.DeepEqual(gotDescendingReasons, wantDescendingReasons) {
		t.Fatalf("descending reasons = %v, want %v (the exact reverse of ascending %v)",
			gotDescendingReasons, wantDescendingReasons, ascendingReasons)
	}
}

func TestBatchCreateStatusTransitionsRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Status Log Rollback"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "audit target"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	const reason = "batch status rollback test"
	err = store.BatchCreateStatusTransitions(ctx, []model.CreateStatusTransition{
		{
			TaskID:     task.ID,
			FromStatus: string(model.TaskStatusClaimed),
			ToStatus:   string(model.TaskStatusInProgress),
			ChangedBy:  model.SystemAgentID,
			Reason:     reason,
		},
		{
			TaskID:     "missing-task",
			FromStatus: string(model.TaskStatusClaimed),
			ToStatus:   string(model.TaskStatusInProgress),
			ChangedBy:  model.SystemAgentID,
			Reason:     reason,
		},
	})
	if !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("BatchCreateStatusTransitions error = %v, want ErrNotFound", err)
	}

	logs, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	for _, l := range logs {
		if l.Reason == reason {
			t.Fatalf("found batch status-log row after rollback: %+v", l)
		}
	}
}

func TestBatchCreateStatusTransitionsInsertsAllRows(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Status Log Batch Insert"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "audit target"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	want := []model.CreateStatusTransition{
		{
			TaskID:     task.ID,
			FromStatus: string(model.TaskStatusTodo),
			ToStatus:   string(model.TaskStatusClaimed),
			ChangedBy:  model.SystemAgentID,
			Reason:     "claimed",
		},
		{
			TaskID:     task.ID,
			FromStatus: string(model.TaskStatusClaimed),
			ToStatus:   string(model.TaskStatusInProgress),
			ChangedBy:  model.SystemAgentID,
			Reason:     "started",
		},
	}
	if err := store.BatchCreateStatusTransitions(ctx, want); err != nil {
		t.Fatalf("BatchCreateStatusTransitions: %v", err)
	}

	logs, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(logs) != len(want) {
		t.Fatalf("got %d status-log rows, want %d", len(logs), len(want))
	}
	// The multi-row INSERT must persist every row with a generated ID and a
	// parsed changed_at. Two rows may share a changed_at timestamp, so assert on
	// the set of (reason) keys rather than positional order.
	seen := make(map[string]bool, len(logs))
	for _, l := range logs {
		if l.ID == "" {
			t.Fatalf("row %+v has empty ID", l)
		}
		if l.ChangedAt.IsZero() {
			t.Fatalf("row %+v has zero changed_at", l)
		}
		seen[l.Reason] = true
	}
	for _, w := range want {
		if !seen[w.Reason] {
			t.Fatalf("missing status-log row with reason %q", w.Reason)
		}
	}
}

func TestBatchCreateStatusTransitionsEmptyIsNoop(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	if err := store.BatchCreateStatusTransitions(ctx, nil); err != nil {
		t.Fatalf("BatchCreateStatusTransitions(nil): %v", err)
	}
}

// TestBatchCreateStatusTransitionsChunksLargeBatch inserts more rows than the
// SQLite bound-variable limit allows in a single statement (>142 rows at 7
// params each), exercising the multi-chunk path. All rows must persist.
func TestBatchCreateStatusTransitionsChunksLargeBatch(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Status Log Chunk"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "audit target"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	const n = 250 // 250*7 = 1750 bound params, well over SQLite's 999 limit
	ps := make([]model.CreateStatusTransition, n)
	for i := range ps {
		ps[i] = model.CreateStatusTransition{
			TaskID:     task.ID,
			FromStatus: string(model.TaskStatusClaimed),
			ToStatus:   string(model.TaskStatusInProgress),
			ChangedBy:  model.SystemAgentID,
			Reason:     "chunk",
		}
	}
	if err := store.BatchCreateStatusTransitions(ctx, ps); err != nil {
		t.Fatalf("BatchCreateStatusTransitions(%d rows): %v", n, err)
	}

	logs, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(logs) != n {
		t.Fatalf("got %d status-log rows, want %d", len(logs), n)
	}
}

// TestBatchCreateStatusTransitionsRollsBackAcrossChunks verifies that a FK
// violation in a later chunk rolls back rows already inserted by earlier chunks,
// preserving the all-or-nothing contract even when the batch spans multiple
// INSERT statements.
func TestBatchCreateStatusTransitionsRollsBackAcrossChunks(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Status Log Chunk Rollback"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "audit target"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	const reason = "chunk rollback"
	// First chunk (100 rows) is valid; the bad row lands in the second chunk.
	ps := make([]model.CreateStatusTransition, 0, 150)
	for i := 0; i < 150; i++ {
		taskID := task.ID
		if i == 120 {
			taskID = "missing-task"
		}
		ps = append(ps, model.CreateStatusTransition{
			TaskID:     taskID,
			FromStatus: string(model.TaskStatusClaimed),
			ToStatus:   string(model.TaskStatusInProgress),
			ChangedBy:  model.SystemAgentID,
			Reason:     reason,
		})
	}

	if err := store.BatchCreateStatusTransitions(ctx, ps); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("BatchCreateStatusTransitions error = %v, want ErrNotFound", err)
	}

	logs, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	for _, l := range logs {
		if l.Reason == reason {
			t.Fatalf("found batch status-log row after cross-chunk rollback: %+v", l)
		}
	}
}
