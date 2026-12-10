package sqlite

import (
	"context"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestListOffsetOnlyPaging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "offset-only paging"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	tasks := make([]*model.Task, 3)
	for i := range tasks {
		tasks[i], err = store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "task"})
		if err != nil {
			t.Fatalf("CreateTask %d: %v", i, err)
		}
	}

	for i := range tasks {
		if _, err := store.CreateReviewResult(ctx, model.CreateReviewResult{
			TaskID: tasks[i].ID, ReviewType: model.ReviewTypeCode,
			Verdict: model.ReviewVerdictApproved, FindingsJSON: `[]`,
		}); err != nil {
			t.Fatalf("CreateReviewResult %d: %v", i, err)
		}
		if _, err := store.CreateWorkLog(ctx, model.CreateWorkLog{
			TaskID: tasks[i].ID, AgentName: "agent", EventType: model.WorkLogEventProgress, Summary: "work",
		}); err != nil {
			t.Fatalf("CreateWorkLog %d: %v", i, err)
		}
		if _, err := store.BeginWorkSession(ctx, model.BeginWorkSession{
			AgentID: "agent", TaskID: tasks[i].ID, RepoRoot: "/repo", ExecutionSource: "test",
		}); err != nil {
			t.Fatalf("BeginWorkSession %d: %v", i, err)
		}
		if _, err := store.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID: tasks[i].ID, FromStatus: string(model.TaskStatusTodo),
			ToStatus: string(model.TaskStatusClaimed), ChangedBy: "agent", Reason: "test",
		}); err != nil {
			t.Fatalf("CreateStatusTransition %d: %v", i, err)
		}
		if _, err := store.CreateTaskProgress(ctx, model.CreateTaskProgress{
			TaskID: tasks[i].ID, Percentage: i * 10, Notes: "progress",
		}); err != nil {
			t.Fatalf("CreateTaskProgress %d: %v", i, err)
		}
		if _, err := store.CreateRelationship(ctx, model.CreateRelationship{
			SourceID: tasks[i].ID, SourceType: "task", TargetID: project.ID,
			TargetType: "project", RelationType: model.RelationTypeRelated,
		}); err != nil {
			t.Fatalf("CreateRelationship %d: %v", i, err)
		}
	}

	entities := NewEntityStore(store.db, store)
	if err := entities.EnsureEntity(ctx, "paging_widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := entities.CreateEntity(ctx, "paging_widget", map[string]any{"rank": i}); err != nil {
			t.Fatalf("CreateEntity %d: %v", i, err)
		}
	}

	tests := []struct {
		name string
		list func(offset int) ([]string, error)
	}{
		{name: "tasks", list: func(offset int) ([]string, error) {
			rows, err := store.ListTasks(ctx, storage.TaskFilter{Offset: offset})
			return idsOf(rows, func(v model.Task) string { return v.ID }), err
		}},
		{name: "review results", list: func(offset int) ([]string, error) {
			rows, err := store.ListReviewResults(ctx, storage.ReviewResultFilter{Offset: offset})
			return idsOf(rows, func(v model.ReviewResult) string { return v.ID }), err
		}},
		{name: "work logs", list: func(offset int) ([]string, error) {
			rows, err := store.ListWorkLogs(ctx, storage.WorkLogFilter{Offset: offset})
			return idsOf(rows, func(v model.WorkLog) string { return v.ID }), err
		}},
		{name: "work sessions", list: func(offset int) ([]string, error) {
			rows, err := store.ListWorkSessions(ctx, storage.WorkSessionFilter{Offset: offset})
			return idsOf(rows, func(v model.WorkSession) string { return v.ID }), err
		}},
		{name: "status transitions", list: func(offset int) ([]string, error) {
			rows, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{Offset: offset})
			return idsOf(rows, func(v model.StatusTransition) string { return v.ID }), err
		}},
		{name: "task progress", list: func(offset int) ([]string, error) {
			rows, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{Offset: offset})
			return idsOf(rows, func(v model.TaskProgress) string { return v.ID }), err
		}},
		{name: "relationships", list: func(offset int) ([]string, error) {
			rows, err := store.ListRelationships(ctx, storage.KnowledgeRelFilter{Offset: offset})
			return idsOf(rows, func(v model.KnowledgeRelationship) string { return v.ID }), err
		}},
		{name: "entities", list: func(offset int) ([]string, error) {
			rows, err := entities.ListEntities(ctx, "paging_widget", storage.EntityFilter{Offset: offset})
			if err != nil {
				return nil, err
			}
			ids := make([]string, len(rows))
			for i := range rows {
				ids[i] = rows[i]["id"].(string)
			}
			return ids, nil
		}},
		{name: "finishList", list: func(offset int) ([]string, error) {
			rows, err := store.ListProjects(ctx, storage.ProjectFilter{Offset: offset})
			return idsOf(rows, func(v model.Project) string { return v.ID }), err
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			all, err := tc.list(0)
			if err != nil {
				t.Fatalf("unpaged list: %v", err)
			}
			if len(all) < 3 && tc.name != "finishList" {
				t.Fatalf("unpaged list returned %d rows, want at least 3", len(all))
			}
			if tc.name == "finishList" {
				// Projects exercises the shared finishList call site. Add two more
				// rows after obtaining the first ID so the same assertion applies.
				for i := 0; i < 2; i++ {
					if _, err := store.CreateProject(ctx, model.CreateProject{Name: "more"}); err != nil {
						t.Fatalf("CreateProject: %v", err)
					}
				}
				all, err = tc.list(0)
				if err != nil {
					t.Fatalf("unpaged list after inserts: %v", err)
				}
			}
			got, err := tc.list(1)
			if err != nil {
				t.Fatalf("offset-only list: %v", err)
			}
			if want := all[1:]; !reflect.DeepEqual(got, want) {
				t.Fatalf("offset-only IDs = %v, want %v", got, want)
			}
		})
	}
}

func idsOf[T any](rows []T, id func(T) string) []string {
	result := make([]string, len(rows))
	for i := range rows {
		result[i] = id(rows[i])
	}
	return result
}
