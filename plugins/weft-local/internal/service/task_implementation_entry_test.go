package service

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func dependencyEntryFixture(t *testing.T, status model.TaskStatus) (*TaskService, *pluginsqlite.SQLiteStore, *model.Task, *model.Task) {
	t.Helper()
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	row, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "dependent", Status: string(status)})
	if err != nil {
		t.Fatal(err)
	}
	blocker, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "prerequisite"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: row.ID, DependsOnTaskID: blocker.ID}); err != nil {
		t.Fatal(err)
	}
	return svc, store, row, blocker
}

func dependencyEntryOwned(t *testing.T, store *pluginsqlite.SQLiteStore, row *model.Task) *model.Task {
	t.Helper()
	actor := "owner"
	now := time.Now()
	stamp := &now
	return updateTaskLifecycleForServiceTest(t, context.Background(), store, row.ID, testTaskLifecycleUpdate{claimedBy: &actor, claimedAt: &stamp})
}

func dependencyEntryComplete(t *testing.T, svc *TaskService, blocker *model.Task) {
	t.Helper()
	if _, err := svc.Claim(t.Context(), blocker.ID, "prerequisite-owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, blocker.ID)
	if _, err := svc.TransitionTask(context.Background(), blocker.ID, TaskTransitionCommand{Status: model.TaskStatusCompleted, Force: true, Reason: "prerequisite complete"}); err != nil {
		t.Fatal(err)
	}
}

func dependencyEntryStart(t *testing.T, svc *TaskService, store *pluginsqlite.SQLiteStore, row *model.Task, path string) error {
	t.Helper()
	ctx := context.Background()
	target := model.TaskStatusInProgress
	switch path {
	case "transition":
		_, err := svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: target, Reason: "start"})
		return err
	case "lifecycle":
		_, err := svc.ApplyTaskLifecycle(ctx, row.ID, TaskLifecycleCommand{Status: &target, Reason: "start"})
		return err
	case "combined":
		title := "implementation title"
		_, err := svc.UpdateAndTransition(ctx, row.ID, TaskUpdateCommand{Status: &target, Fields: TaskDataFields{Title: &title}, Reason: "start"})
		return err
	case "workflow":
		workflow := NewTaskService(DepsFromFullStore(store), WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }))
		return workflow.EnterWorkflowState(ctx, row.ID, "owner", "", "in_progress")
	case "batch_bulk", "batch_fallback":
		if path == "batch_fallback" {
			svc.deps.Lifecycle.LifecycleStore = nonBulkTaskLifecycleStore{store}
		}
		_, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{ProjectID: row.ProjectID, Status: row.Status}, model.BatchTaskUpdate{Status: &target}, false)
		return err
	default:
		t.Fatalf("unknown entry %s", path)
		return nil
	}
}

func TestDependencyEntryRealPaths(t *testing.T) {
	for _, path := range []string{"transition", "lifecycle", "combined", "workflow", "batch_bulk", "batch_fallback"} {
		t.Run(path, func(t *testing.T) {
			svc, store, row, blocker := dependencyEntryFixture(t, model.TaskStatusTodo)
			var err error
			row, err = svc.Claim(context.Background(), row.ID, "owner")
			if err != nil {
				t.Fatal(err)
			}
			before := *row
			t.Run("blocked", func(t *testing.T) {
				history, err := store.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: row.ID})
				if err != nil {
					t.Fatal(err)
				}
				progress, err := store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: row.ID})
				if err != nil {
					t.Fatal(err)
				}
				err = dependencyEntryStart(t, svc, store, row, path)
				if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), blocker.ID) {
					t.Errorf("blocked entry must refuse naming %s: %v", blocker.ID, err)
				}
				after, err := store.GetTask(context.Background(), row.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(*after, before) {
					t.Errorf("refusal mutated task: before=%+v after=%+v", before, after)
				}
				latestHistory, err := store.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: row.ID})
				if err != nil {
					t.Fatal(err)
				}
				latestProgress, err := store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: row.ID})
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(history, latestHistory) || !reflect.DeepEqual(progress, latestProgress) {
					t.Error("refusal wrote history/progress")
				}
			})
			// Reset independently if a mutant admitted entry so the positive control
			// still checks a real claimed-to-work transition.
			claimed := model.TaskStatusClaimed
			row = updateTaskLifecycleForServiceTest(t, context.Background(), store, row.ID, testTaskLifecycleUpdate{status: &claimed})
			dependencyEntryComplete(t, svc, blocker)
			t.Run("completed", func(t *testing.T) {
				if err := dependencyEntryStart(t, svc, store, row, path); err != nil {
					t.Fatal(err)
				}
				after, err := store.GetTask(context.Background(), row.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != model.TaskStatusInProgress {
					t.Fatalf("entry status=%s", after.Status)
				}
			})
		})
	}
}

func TestDependencyEntryDesignPrecedence(t *testing.T) {
	for _, path := range []string{"transition", "lifecycle", "combined", "workflow", "batch_bulk", "batch_fallback"} {
		t.Run(path, func(t *testing.T) {
			svc, store, row, blocker := dependencyEntryFixture(t, model.TaskStatusNeedsDesign)
			row = dependencyEntryOwned(t, store, row)
			reader := &dependencyEntryReader{TaskDependencyStore: store}
			svc.deps.Dependencies = reader
			err := dependencyEntryStart(t, svc, store, row, path)
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("want invalid: %v", err)
			}
			if path != "workflow" && path != "combined" && reader.calls != 1 {
				t.Fatalf("combined refusal queried dependencies %d times", reader.calls)
			}
			if path == "combined" && reader.calls != 0 {
				t.Fatal("combined entry used root dependency reader instead of transaction")
			}
			msg := err.Error()
			design, ids := strings.Index(msg, "needs_design"), strings.Index(msg, blocker.ID)
			if design < 0 || ids <= design || !strings.Contains(msg, "design requirement") {
				t.Fatalf("design refusal must precede blocker ids: %v", err)
			}
			after, err := store.GetTask(context.Background(), row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, row) {
				t.Fatal("refused design start mutated task")
			}
		})
	}
}

func TestDependencyClaimAndProgressNeutral(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusNeedsDesign, model.TaskStatusTodo} {
		t.Run(string(status), func(t *testing.T) {
			svc, store, row, blocker := dependencyEntryFixture(t, status)
			row, err := svc.Claim(context.Background(), row.ID, "owner")
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != model.TaskStatusClaimed {
				t.Fatalf("claim started work: %s", row.Status)
			}
			for _, completed := range []bool{false, true} {
				if completed {
					dependencyEntryComplete(t, svc, blocker)
				}
				if _, err := svc.LogProgress(context.Background(), row.ID, "owner", 20, "progress"); err != nil {
					t.Fatal(err)
				}
				after, err := store.GetTask(context.Background(), row.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != model.TaskStatusClaimed {
					t.Fatalf("progress started work, completed=%v: %s", completed, after.Status)
				}
			}
		})
	}
}

func TestDependencyEntryOverrides(t *testing.T) {
	for _, path := range []string{"forced", "forced_batch", "reconcile"} {
		t.Run(path, func(t *testing.T) {
			svc, store, row, _ := dependencyEntryFixture(t, model.TaskStatusTodo)
			row, err := svc.Claim(context.Background(), row.ID, "owner")
			if err != nil {
				t.Fatal(err)
			}
			target := model.TaskStatusInProgress
			switch path {
			case "forced":
				_, err = svc.TransitionTask(context.Background(), row.ID, TaskTransitionCommand{Status: target, Force: true, Reason: "coordinator override"})
			case "forced_batch":
				_, err = svc.BatchUpdate(context.Background(), model.BatchTaskFilter{ProjectID: row.ProjectID, Status: row.Status}, model.BatchTaskUpdate{Status: &target}, true)
			case "reconcile":
				_, err = svc.ReconcileRemoteLifecycle(context.Background(), row.ID, RemoteLifecycleTarget{Status: target, Actor: "owner"}, "*coordinator*", RemoteLifecycleMetadata{Source: "cloud", Reason: "authoritative replay"})
			}
			if err != nil {
				t.Fatal(err)
			}
			after, err := store.GetTask(context.Background(), row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Status != target {
				t.Fatalf("deliberate override refused: %s", after.Status)
			}
		})
	}
}

type dependencyEntryReader struct {
	storage.TaskDependencyStore
	calls   int
	extra   []model.TaskDependency
	failure error
}

func (r *dependencyEntryReader) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	r.calls++
	if r.failure != nil {
		return nil, r.failure
	}
	rows, err := r.TaskDependencyStore.ListTaskDependencies(ctx, filter)
	return append(rows, r.extra...), err
}

type dependencyEntryReads struct {
	storage.TaskStore
	reads map[string]int
}

func (s dependencyEntryReads) GetTask(ctx context.Context, id string) (*model.Task, error) {
	s.reads[id]++
	return s.TaskStore.GetTask(ctx, id)
}

func TestDependencyEntryEvidence(t *testing.T) {
	ctx := context.Background()
	svc, store, row, blocker := dependencyEntryFixture(t, model.TaskStatusTodo)
	row, err := svc.Claim(ctx, row.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Create(ctx, model.CreateTask{ProjectID: row.ProjectID, Title: "second prerequisite"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: row.ID, DependsOnTaskID: second.ID}); err != nil {
		t.Fatal(err)
	}
	reader := &dependencyEntryReader{TaskDependencyStore: store, extra: []model.TaskDependency{{TaskID: row.ID, DependsOnTaskID: blocker.ID}}}
	reads := map[string]int{}
	svc.deps.Dependencies = reader
	svc.deps.CRUD.Store = dependencyEntryReads{store, reads}
	_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress})
	ids := []string{blocker.ID, second.ID}
	slices.Sort(ids)
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), strings.Join(ids, ", ")) || reader.calls != 1 || reads[blocker.ID] != 1 || reads[second.ID] != 1 {
		t.Fatalf("one sorted/deduplicated evidence observation: %v calls=%d reads=%v", err, reader.calls, reads)
	}
	fault := errors.New("dependency provider offline")
	reader.failure = fault
	_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress})
	if !errors.Is(err, fault) || !strings.Contains(err.Error(), "cannot verify blocking dependencies") {
		t.Fatalf("evidence failure did not fail closed: %v", err)
	}
	svc.deps.Dependencies = nil
	_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress})
	if err == nil || !strings.Contains(err.Error(), "reader unavailable") {
		t.Fatalf("missing reader admitted entry: %v", err)
	}
}

func TestDependencyEntryEdgeRemovalAndDirection(t *testing.T) {
	ctx := context.Background()
	svc, store, row, blocker := dependencyEntryFixture(t, model.TaskStatusTodo)
	row, err := svc.Claim(ctx, row.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	edges, err := store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: row.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteTaskDependency(ctx, edges[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: blocker.ID, DependsOnTaskID: row.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress}); err != nil {
		t.Fatalf("incoming dependency must not block implementation: %v", err)
	}
}

func TestDependencyDesignProgressNeutral(t *testing.T) {
	svc, store, row, blocker := dependencyEntryFixture(t, model.TaskStatusNeedsDesign)
	row = dependencyEntryOwned(t, store, row)
	for _, completed := range []bool{false, true} {
		if completed {
			dependencyEntryComplete(t, svc, blocker)
		}
		if _, err := svc.LogProgress(context.Background(), row.ID, "owner", 20, "design work without approval"); err != nil {
			t.Fatal(err)
		}
		after, err := store.GetTask(context.Background(), row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Status != model.TaskStatusNeedsDesign {
			t.Fatalf("design progress changed status, completed=%v: %s", completed, after.Status)
		}
	}
}
