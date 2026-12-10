package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func newTaskStoreForTest(t *testing.T) *SQLiteStore {
	t.Helper()
	dir := t.TempDir()
	store, err := New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestUpdateTaskDataExcludesLifecycleFields(t *testing.T) {
	updateType := reflect.TypeOf(model.UpdateTaskData{})
	for _, field := range []string{"Status", "ClaimedBy", "ClaimedAt", "CompletedAt"} {
		if _, ok := updateType.FieldByName(field); ok {
			t.Fatalf("UpdateTaskData exposes lifecycle field %s", field)
		}
	}
}

func TestBatchUpdateTasksRejectsStatus(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Lifecycle Guard"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "Guarded task"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	completed := model.TaskStatusCompleted
	_, err = store.BatchUpdateTasks(ctx, model.BatchTaskFilter{ProjectID: project.ID}, model.BatchTaskUpdate{Status: &completed})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("BatchUpdateTasks status error = %v, want ErrInvalid", err)
	}
}

// TestBatchUpdateTasksRejectsUnsupportedFields pins the storage-layer fix
// for the silent NeedsDesign drop: the storage layer now
// explicitly rejects every BatchTaskUpdate field it cannot apply so the
// service layer (or any direct caller) gets a loud ErrInvalid instead of
// a misleading success. Description and AcceptanceCriteria are not part
// of the batch contract — they are single-task only — and trying to
// pipe them through batch is also rejected.
func TestBatchUpdateTasksRejectsUnsupportedFields(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Silent Drop Guard"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "Guarded task"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	needsDesign := true
	desc := "should not apply via batch"
	ac := "should not apply via batch"

	cases := []struct {
		name   string
		update model.BatchTaskUpdate
	}{
		{name: "needs_design", update: model.BatchTaskUpdate{NeedsDesign: &needsDesign}},
		{name: "description", update: model.BatchTaskUpdate{Description: &desc}},
		{name: "acceptance_criteria", update: model.BatchTaskUpdate{AcceptanceCriteria: &ac}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.BatchUpdateTasks(ctx, model.BatchTaskFilter{ProjectID: project.ID}, tc.update)
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("BatchUpdateTasks(%s) error = %v, want ErrInvalid", tc.name, err)
			}
		})
	}
}

// TestBug2_DeleteTaskCascadesDependencies pins the local-side fix for
// the delete-cascade parity gap. Before the fix, DELETE FROM tasks left
// orphan rows in task_dependencies that referenced the deleted task on
// either side. Subsequent plan-review then flagged the orphans as
// "stale task ID" findings. The fix adds a cascade DELETE on
// task_dependencies inside deleteTask. This test creates two tasks,
// links them with a dependency in both directions, deletes one task,
// and asserts the orphan row is gone.
func TestBug2_DeleteTaskCascadesDependencies(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Cascade fixture"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	taskA, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "A"})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	taskB, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "B"})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}
	taskC, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "C"})
	if err != nil {
		t.Fatalf("CreateTask C: %v", err)
	}

	// B depends on A (so A is the blocker)
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{
		TaskID:          taskB.ID,
		DependsOnTaskID: taskA.ID,
	}); err != nil {
		t.Fatalf("CreateTaskDependency B->A: %v", err)
	}
	// A depends on C (so A is also the dependent)
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{
		TaskID:          taskA.ID,
		DependsOnTaskID: taskC.ID,
	}); err != nil {
		t.Fatalf("CreateTaskDependency A->C: %v", err)
	}

	// Sanity check: both rows exist.
	depsBeforeBlocked, err := store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: taskA.ID})
	if err != nil {
		t.Fatalf("ListTaskDependencies blocked_by A: %v", err)
	}
	if len(depsBeforeBlocked) != 1 {
		t.Fatalf("before delete: A->C dep count = %d, want 1", len(depsBeforeBlocked))
	}
	depsBeforeBlocking, err := store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{DependsOnTaskID: taskA.ID})
	if err != nil {
		t.Fatalf("ListTaskDependencies blocking A: %v", err)
	}
	if len(depsBeforeBlocking) != 1 {
		t.Fatalf("before delete: B->A dep count = %d, want 1", len(depsBeforeBlocking))
	}

	if err := store.DeleteTask(ctx, taskA.ID); err != nil {
		t.Fatalf("DeleteTask A: %v", err)
	}

	// After delete: list_deps from B (the surviving dependent) must no
	// longer return any row referencing A.
	depsAfter, err := store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: taskB.ID})
	if err != nil {
		t.Fatalf("ListTaskDependencies B: %v", err)
	}
	for _, d := range depsAfter {
		if d.DependsOnTaskID == taskA.ID {
			t.Fatalf("orphan dep row survived delete: B->%s", taskA.ID)
		}
	}

	// And list_deps from C (the surviving blocker) likewise.
	depsAfterC, err := store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{DependsOnTaskID: taskC.ID})
	if err != nil {
		t.Fatalf("ListTaskDependencies C: %v", err)
	}
	for _, d := range depsAfterC {
		if d.TaskID == taskA.ID {
			t.Fatalf("orphan dep row survived delete: %s->C", taskA.ID)
		}
	}
}

// TestSQLiteStore_CreateTask_DefaultsLockedByEmpty is the storage
// round-trip guard for the LockedBy phantom fix.
// CreateTask never sets the lock; GetTask must return "" not garbage.
func TestSQLiteStore_CreateTask_DefaultsLockedByEmpty(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "LockedBy Default"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "Fresh task"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.LockedBy != "" {
		t.Fatalf("post-Create LockedBy = %q, want \"\"", task.LockedBy)
	}
	read, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if read.LockedBy != "" {
		t.Fatalf("GetTask LockedBy = %q, want \"\"", read.LockedBy)
	}
}

// TestSQLiteStore_UpdateTaskData_LockedByRoundTrip pins the LockedBy
// data-path round-trip: UpdateTaskData{LockedBy: ptr("...")} writes via
// execTaskUpdate, GetTask reads via scanTask, both must agree. Also covers
// the clear-the-lock case (empty string).
func TestSQLiteStore_UpdateTaskData_LockedByRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "LockedBy Round-Trip"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "Lock me"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Set the lock.
	lock := "worker-runtime-a"
	updated, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		LockedBy:          &lock,
		ExpectedUpdatedAt: &task.UpdatedAt,
	})
	if err != nil {
		t.Fatalf("UpdateTask set lock: %v", err)
	}
	if updated.LockedBy != "worker-runtime-a" {
		t.Errorf("post-set LockedBy = %q, want worker-runtime-a", updated.LockedBy)
	}
	read, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask after set: %v", err)
	}
	if read.LockedBy != "worker-runtime-a" {
		t.Errorf("GetTask after set LockedBy = %q, want worker-runtime-a", read.LockedBy)
	}

	// Clear the lock (empty string).
	empty := ""
	cleared, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		LockedBy:          &empty,
		ExpectedUpdatedAt: &updated.UpdatedAt,
	})
	if err != nil {
		t.Fatalf("UpdateTask clear lock: %v", err)
	}
	if cleared.LockedBy != "" {
		t.Errorf("post-clear LockedBy = %q, want \"\"", cleared.LockedBy)
	}
}

// TestSQLiteStore_ListTasks_PopulatesLockedBy ensures the list path also
// exercises the new column read (scanTask covers both code paths but
// pinning the list scan separately catches a regression like an earlier
// review-results SELECT/INSERT column-mismatch where the column existed
// but was never read).
func TestSQLiteStore_ListTasks_PopulatesLockedBy(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "List Lock"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	t1, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "T1"})
	if err != nil {
		t.Fatalf("CreateTask T1: %v", err)
	}
	t2, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "T2"})
	if err != nil {
		t.Fatalf("CreateTask T2: %v", err)
	}
	lockA := "lock-a"
	lockB := "lock-b"
	if _, err := store.UpdateTask(ctx, t1.ID, model.UpdateTaskData{
		LockedBy:          &lockA,
		ExpectedUpdatedAt: &t1.UpdatedAt,
	}); err != nil {
		t.Fatalf("UpdateTask T1: %v", err)
	}
	if _, err := store.UpdateTask(ctx, t2.ID, model.UpdateTaskData{
		LockedBy:          &lockB,
		ExpectedUpdatedAt: &t2.UpdatedAt,
	}); err != nil {
		t.Fatalf("UpdateTask T2: %v", err)
	}

	tasks, err := store.ListTasks(ctx, storage.TaskFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	got := map[string]string{}
	for _, task := range tasks {
		got[task.ID] = task.LockedBy
	}
	if got[t1.ID] != "lock-a" {
		t.Errorf("T1 LockedBy = %q, want lock-a", got[t1.ID])
	}
	if got[t2.ID] != "lock-b" {
		t.Errorf("T2 LockedBy = %q, want lock-b", got[t2.ID])
	}
}

// TestSQLiteStore_TasksTable_HasLockedByColumn pins the expected schema shape:
// fresh DBs created at the current SchemaVersion must carry the locked_by column.
// Catches a regression where schema.go's DDL drops the column but the
// migration step still claims to run.
func TestSQLiteStore_TasksTable_HasLockedByColumn(t *testing.T) {
	store := newTaskStoreForTest(t)
	rows, err := store.db.Query(`PRAGMA table_info(tasks)`)
	if err != nil {
		t.Fatalf("PRAGMA table_info: %v", err)
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		var (
			cid     int
			name    string
			colType string
			notNull int
			dflt    interface{}
			pk      int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if name == "locked_by" {
			found = true
		}
	}
	if !found {
		t.Fatal("tasks table missing locked_by column at current SchemaVersion")
	}
}

// TestSQLiteStore_TasksTable_NoStatusEnumCheck pins the deliberate
// CHECK-drop: a fresh DB must accept any status string at the DB layer
// (validation moves to Go). The simplest empirical proof is to try
// inserting a row with one of the previously-rejected statuses.
func TestSQLiteStore_TasksTable_NoStatusEnumCheck(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "NoCheck"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	// Insert directly via raw SQL bypassing CreateTask's defaults so we
	// exercise the schema-level CHECK (or its absence).
	_, err = store.db.ExecContext(ctx,
		`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, created_at, updated_at)
		 VALUES ('verified-task', ?, 'Verified', 'verified', 'medium', '',
		         '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		project.ID,
	)
	if err != nil {
		t.Fatalf("INSERT status=verified must succeed (status CHECK dropped in v32): %v", err)
	}
	// And reviewing.
	_, err = store.db.ExecContext(ctx,
		`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, created_at, updated_at)
		 VALUES ('reviewing-task', ?, 'Reviewing', 'reviewing', 'medium', '',
		         '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		project.ID,
	)
	if err != nil {
		t.Fatalf("INSERT status=reviewing must succeed: %v", err)
	}
	// And waiting_for_human.
	_, err = store.db.ExecContext(ctx,
		`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, created_at, updated_at)
		 VALUES ('wfh-task', ?, 'WFH', 'waiting_for_human', 'medium', '',
		         '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		project.ID,
	)
	if err != nil {
		t.Fatalf("INSERT status=waiting_for_human must succeed: %v", err)
	}
}

// TestSQLiteStore_UpdateTask_ReturningReflectsWrite pins the single-read update
// path: UpdateTask now applies the write and returns the post-write row via a
// single RETURNING UPDATE (no follow-up getTask). The returned record must
// reflect the just-written fields and carry an advanced updated_at, and the
// returned row must match an independent GetTask read (RETURNING and the SELECT
// projection must stay in lock-step).
func TestSQLiteStore_UpdateTask_ReturningReflectsWrite(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Returning Reflects Write"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "before"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	newTitle := "after"
	newDesc := "updated description"
	newHours := 4.5
	updated, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		Title:             &newTitle,
		Description:       &newDesc,
		EstimatedHours:    &newHours,
		ExpectedUpdatedAt: &task.UpdatedAt,
	})
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}

	// The returned record reflects the write directly (came from RETURNING, not
	// a re-read), including untouched columns carried through from the overlay.
	if updated.Title != newTitle {
		t.Errorf("returned Title = %q, want %q", updated.Title, newTitle)
	}
	if updated.Description != newDesc {
		t.Errorf("returned Description = %q, want %q", updated.Description, newDesc)
	}
	if updated.EstimatedHours != newHours {
		t.Errorf("returned EstimatedHours = %v, want %v", updated.EstimatedHours, newHours)
	}
	if updated.ProjectID != project.ID {
		t.Errorf("returned ProjectID = %q, want %q", updated.ProjectID, project.ID)
	}
	if !updated.UpdatedAt.After(task.UpdatedAt) {
		t.Errorf("returned UpdatedAt = %s, want after %s", updated.UpdatedAt, task.UpdatedAt)
	}

	// The RETURNING-built record must be identical to an independent read.
	read, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if read.Title != updated.Title || read.Description != updated.Description ||
		read.EstimatedHours != updated.EstimatedHours || !read.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Errorf("GetTask = %+v, does not match UpdateTask return %+v", read, updated)
	}
}

func TestSQLiteStore_UpdateTask_RequiresExpectedUpdatedAt(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Task OCC Required"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "occ required"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	newTitle := "missing token"
	if _, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{Title: &newTitle}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("UpdateTask nil ExpectedUpdatedAt error = %v, want ErrInvalid", err)
	}

	zero := time.Time{}
	if _, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		Title:             &newTitle,
		ExpectedUpdatedAt: &zero,
	}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("UpdateTask zero ExpectedUpdatedAt error = %v, want ErrInvalid", err)
	}

	status := model.TaskStatusTodo
	if _, err := store.UpdateTaskLifecycle(ctx, task.ID, sqliteTaskLifecycleUpdate{status: &status}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("UpdateTaskLifecycle nil ExpectedUpdatedAt error = %v, want ErrInvalid", err)
	}

	if _, err := store.UpdateTaskLifecycle(ctx, task.ID, sqliteTaskLifecycleUpdate{
		status:            &status,
		expectedUpdatedAt: &zero,
	}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("UpdateTaskLifecycle zero ExpectedUpdatedAt error = %v, want ErrInvalid", err)
	}
}

// TestSQLiteStore_UpdateTask_StaleExpectedUpdatedAtConflict pins that the OCC
// contract is preserved by the RETURNING rewrite: a stale ExpectedUpdatedAt
// token must still produce ErrConflict (a no-op write that matches zero rows
// surfaces sql.ErrNoRows from the RETURNING scan, mapped to ErrConflict), and a
// matching token must succeed and advance updated_at.
func TestSQLiteStore_UpdateTask_StaleExpectedUpdatedAtConflict(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Task OCC"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "occ"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	stale := task.UpdatedAt
	time.Sleep(time.Millisecond)

	// Advance the row once so the captured token becomes stale.
	first := "first"
	current, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		Title:             &first,
		ExpectedUpdatedAt: &stale,
	})
	if err != nil {
		t.Fatalf("first UpdateTask: %v", err)
	}

	// Stale token -> ErrConflict (lost-update protection intact).
	second := "second"
	if _, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		Title:             &second,
		ExpectedUpdatedAt: &stale,
	}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale ExpectedUpdatedAt error = %v, want ErrConflict", err)
	}

	// Confirm the conflicting write did NOT mutate the row.
	afterConflict, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask after conflict: %v", err)
	}
	if afterConflict.Title != "first" {
		t.Errorf("Title after rejected update = %q, want first (no partial write)", afterConflict.Title)
	}

	// Matching token -> success + advances updated_at.
	fresh := "fresh"
	matching := current.UpdatedAt
	time.Sleep(time.Millisecond)
	got, err := store.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		Title:             &fresh,
		ExpectedUpdatedAt: &matching,
	})
	if err != nil {
		t.Fatalf("matching ExpectedUpdatedAt update: %v", err)
	}
	if got.Title != "fresh" {
		t.Errorf("returned Title = %q, want fresh", got.Title)
	}
	if !got.UpdatedAt.After(matching) {
		t.Errorf("returned UpdatedAt = %s, want after %s", got.UpdatedAt, matching)
	}
}
