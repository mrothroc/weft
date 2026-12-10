package sqlite

import (
	"context"
	"sort"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestRoutedListsStablePaginationOnTiedSortKey(t *testing.T) {
	tests := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "review results created_at DESC id DESC", run: testReviewResultTiePaging},
		{name: "work logs created_at ASC rowid ASC", run: testWorkLogTiePaging},
		{name: "work sessions created_at DESC id DESC", run: testWorkSessionTiePaging},
		{name: "status transitions changed_at ASC rowid ASC", run: testStatusTransitionTiePaging},
		{name: "task progress logged_at ASC rowid ASC", run: testTaskProgressTiePaging},
		{name: "relationships created_at DESC id DESC", run: testRelationshipTiePaging},
	}
	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

func testReviewResultTiePaging(t *testing.T) {
	ctx, store, tasks := pagingTasks(t)
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		row, err := store.CreateReviewResult(ctx, model.CreateReviewResult{
			TaskID: task.ID, ReviewType: model.ReviewTypeCode,
			Verdict: model.ReviewVerdictApproved, FindingsJSON: `[]`,
		})
		if err != nil {
			t.Fatalf("CreateReviewResult: %v", err)
		}
		ids = append(ids, row.ID)
	}
	setTiedTimestamp(t, ctx, store, "review_results", "created_at")
	want := descendingIDs(ids)
	assertUnitPages(t, want, func(limit, offset int) ([]string, error) {
		rows, err := store.ListReviewResults(ctx, storage.ReviewResultFilter{Limit: limit, Offset: offset})
		return idsOf(rows, func(v model.ReviewResult) string { return v.ID }), err
	})
}

func testWorkLogTiePaging(t *testing.T) {
	ctx, store, tasks := pagingTasks(t)
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		row, err := store.CreateWorkLog(ctx, model.CreateWorkLog{
			TaskID: task.ID, AgentName: "agent", EventType: model.WorkLogEventProgress, Summary: "work",
		})
		if err != nil {
			t.Fatalf("CreateWorkLog: %v", err)
		}
		ids = append(ids, row.ID)
	}
	setTiedTimestamp(t, ctx, store, "work_logs", "created_at")
	assertUnitPages(t, ids, func(limit, offset int) ([]string, error) {
		rows, err := store.ListWorkLogs(ctx, storage.WorkLogFilter{Limit: limit, Offset: offset})
		return idsOf(rows, func(v model.WorkLog) string { return v.ID }), err
	})
}

func testWorkSessionTiePaging(t *testing.T) {
	ctx, store, tasks := pagingTasks(t)
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		row, err := store.BeginWorkSession(ctx, model.BeginWorkSession{
			AgentID: "agent", TaskID: task.ID, RepoRoot: "/repo", ExecutionSource: "test",
		})
		if err != nil {
			t.Fatalf("BeginWorkSession: %v", err)
		}
		ids = append(ids, row.ID)
	}
	setTiedTimestamp(t, ctx, store, "work_sessions", "created_at")
	want := descendingIDs(ids)
	assertUnitPages(t, want, func(limit, offset int) ([]string, error) {
		rows, err := store.ListWorkSessions(ctx, storage.WorkSessionFilter{Limit: limit, Offset: offset})
		return idsOf(rows, func(v model.WorkSession) string { return v.ID }), err
	})
}

func testStatusTransitionTiePaging(t *testing.T) {
	ctx, store, tasks := pagingTasks(t)
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		row, err := store.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID: task.ID, FromStatus: string(model.TaskStatusTodo),
			ToStatus: string(model.TaskStatusClaimed), ChangedBy: "agent", Reason: "test",
		})
		if err != nil {
			t.Fatalf("CreateStatusTransition: %v", err)
		}
		ids = append(ids, row.ID)
	}
	setTiedTimestamp(t, ctx, store, "task_status_log", "changed_at")
	assertUnitPages(t, ids, func(limit, offset int) ([]string, error) {
		rows, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{Limit: limit, Offset: offset})
		return idsOf(rows, func(v model.StatusTransition) string { return v.ID }), err
	})
}

func testTaskProgressTiePaging(t *testing.T) {
	ctx, store, tasks := pagingTasks(t)
	ids := make([]string, 0, len(tasks))
	for i, task := range tasks {
		row, err := store.CreateTaskProgress(ctx, model.CreateTaskProgress{
			TaskID: task.ID, Percentage: i * 10, Notes: "progress",
		})
		if err != nil {
			t.Fatalf("CreateTaskProgress: %v", err)
		}
		ids = append(ids, row.ID)
	}
	setTiedTimestamp(t, ctx, store, "task_progress", "logged_at")
	assertUnitPages(t, ids, func(limit, offset int) ([]string, error) {
		rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{Limit: limit, Offset: offset})
		return idsOf(rows, func(v model.TaskProgress) string { return v.ID }), err
	})
}

func testRelationshipTiePaging(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		row, err := store.CreateRelationship(ctx, model.CreateRelationship{
			SourceID: "source", SourceType: "task", TargetID: "target",
			TargetType: "task", RelationType: model.RelationTypeRelated,
		})
		if err != nil {
			t.Fatalf("CreateRelationship: %v", err)
		}
		ids = append(ids, row.ID)
	}
	setTiedTimestamp(t, ctx, store, "knowledge_relationships", "created_at")
	want := descendingIDs(ids)
	assertUnitPages(t, want, func(limit, offset int) ([]string, error) {
		rows, err := store.ListRelationships(ctx, storage.KnowledgeRelFilter{Limit: limit, Offset: offset})
		return idsOf(rows, func(v model.KnowledgeRelationship) string { return v.ID }), err
	})
}

func pagingTasks(t *testing.T) (context.Context, *SQLiteStore, []*model.Task) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "paging ties"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	tasks := make([]*model.Task, 3)
	for i := range tasks {
		tasks[i], err = store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "task"})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
	}
	return ctx, store, tasks
}

func setTiedTimestamp(t *testing.T, ctx context.Context, store *SQLiteStore, table, column string) {
	t.Helper()
	stamp := formatTime(time.Date(2026, 2, 2, 3, 4, 5, 0, time.UTC))
	query := "UPDATE " + table + " SET " + column + " = ?"
	if _, err := store.db.ExecContext(ctx, query, stamp); err != nil {
		t.Fatalf("tie %s.%s: %v", table, column, err)
	}
}

func descendingIDs(ids []string) []string {
	want := append([]string(nil), ids...)
	sort.Sort(sort.Reverse(sort.StringSlice(want)))
	return want
}

func assertUnitPages(t *testing.T, want []string, list func(limit, offset int) ([]string, error)) {
	t.Helper()
	got := make([]string, 0, len(want))
	seen := make(map[string]bool, len(want))
	for offset := range want {
		page, err := list(1, offset)
		if err != nil {
			t.Fatalf("list offset %d: %v", offset, err)
		}
		if len(page) != 1 {
			t.Fatalf("list offset %d returned %d rows, want 1", offset, len(page))
		}
		if seen[page[0]] {
			t.Fatalf("duplicate ID %q at offset %d", page[0], offset)
		}
		seen[page[0]] = true
		got = append(got, page[0])
	}
	if !equalStringSlice(got, want) {
		t.Fatalf("paged IDs = %v, want %v", got, want)
	}
}
