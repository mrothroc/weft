package sqlite

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSQLiteStore_ListTaskDependenciesTaskIDsFilter(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "TaskIDs Filter"})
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
	taskD, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "D"})
	if err != nil {
		t.Fatalf("CreateTask D: %v", err)
	}

	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: taskB.ID, DependsOnTaskID: taskA.ID}); err != nil {
		t.Fatalf("CreateTaskDependency B->A: %v", err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: taskC.ID, DependsOnTaskID: taskA.ID}); err != nil {
		t.Fatalf("CreateTaskDependency C->A: %v", err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: taskD.ID, DependsOnTaskID: taskB.ID}); err != nil {
		t.Fatalf("CreateTaskDependency D->B: %v", err)
	}

	deps, err := store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskIDs: []string{taskB.ID, taskD.ID}})
	if err != nil {
		t.Fatalf("ListTaskDependencies TaskIDs: %v", err)
	}
	got := taskDependencySet(deps)
	want := map[string]bool{
		taskB.ID + "->" + taskA.ID: true,
		taskD.ID + "->" + taskB.ID: true,
	}
	if !equalDependencySets(got, want) {
		t.Fatalf("TaskIDs deps = %#v, want %#v", got, want)
	}

	emptyIDs := []string{}
	deps, err = store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskIDs: emptyIDs})
	if err != nil {
		t.Fatalf("ListTaskDependencies empty TaskIDs: %v", err)
	}
	if len(deps) != 0 {
		t.Fatalf("empty TaskIDs returned %d deps, want 0: %+v", len(deps), deps)
	}
}

// nolint:dupl // Per-entity seed boilerplate (create project + two entities)
// mirrors the release-dependency cycle test; the shared assertion lives in
// assertDependencyCycleRejected. The remaining duplication is the entity setup,
// which differs by type/method and is clearer inline than behind more indirection.
func TestSQLiteStore_CreateTaskDependencyRejectsCycle(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Task Dependency Cycle"})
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

	assertDependencyCycleRejected(t, func(from, to string) error {
		_, depErr := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: from, DependsOnTaskID: to})
		return depErr
	}, taskA.ID, taskB.ID)
}

func taskDependencySet(deps []model.TaskDependency) map[string]bool {
	out := make(map[string]bool, len(deps))
	for _, dep := range deps {
		out[dep.TaskID+"->"+dep.DependsOnTaskID] = true
	}
	return out
}

func equalDependencySets(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		if b[k] != av {
			return false
		}
	}
	return true
}
