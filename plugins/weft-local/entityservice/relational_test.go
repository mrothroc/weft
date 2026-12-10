package entityservice

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newTestProviderFull wires all entity service groups (Core SDLC, Audit/Result,
// Relational) so the relational tests can exercise dependencies and
// status_log against real tasks.
func newTestProviderFull(t *testing.T) (*Provider, *pluginsqlite.SQLiteStore) {
	t.Helper()
	tmp := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmp, "test.db"), tmp, false)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	taskSvc := service.NewTaskService(service.DepsFromFullStore(store))
	provider := NewProvider(Services{
		Projects:            service.NewProjectService(store),
		Releases:            service.NewReleaseService(store),
		Tasks:               taskSvc,
		TaskDependencies:    service.NewTaskDependencyService(store),
		ReleaseDependencies: service.NewReleaseDependencyService(store),
		StatusLogReader:     taskSvc,
	})
	return provider, store
}

// --------------------------------------------------------------------
// TaskDependencies adapter
// --------------------------------------------------------------------

func TestTaskDependencies_Capabilities(t *testing.T) {
	p, _ := newTestProviderFull(t)
	caps := p.Capabilities(KindTaskDependency)
	if !caps.Create || !caps.List || !caps.Delete {
		t.Errorf("task_dependency Capabilities: want Create+List+Delete, got %+v", caps)
	}
	if caps.Update || caps.Get || caps.Lifecycle || caps.History {
		t.Errorf("task_dependency Capabilities: unexpected ops set, got %+v", caps)
	}
}

func TestTaskDependencies_Create_List_Delete(t *testing.T) {
	p, store := newTestProviderFull(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	a, _ := store.CreateTask(ctx, model.CreateTask{ProjectID: pid, Title: "A"})
	b, _ := store.CreateTask(ctx, model.CreateTask{ProjectID: pid, Title: "B"})

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindTaskDependency,
		Data: map[string]any{
			"task_id":            a.ID,
			"depends_on_task_id": b.ID,
		},
	})
	if err != nil {
		t.Fatalf("create dep: %v", err)
	}
	if rec.Data["task_id"] != a.ID {
		t.Errorf("create: task_id = %v", rec.Data["task_id"])
	}

	// List filter by task_id.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindTaskDependency,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "task_id", Op: entity.OpEqual, Value: a.ID},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("list: got %d, want 1", len(rows))
	}

	// Delete.
	if err := p.Delete(ctx, entity.DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// Re-list should be empty.
	rows, _ = p.List(ctx, entity.ListOp{
		Kind: KindTaskDependency,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "task_id", Op: entity.OpEqual, Value: a.ID},
		}},
	})
	if len(rows) != 0 {
		t.Errorf("post-delete list: got %d, want 0", len(rows))
	}
}

func TestTaskDependencies_Create_SelfDep_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProviderFull(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	a, _ := store.CreateTask(ctx, model.CreateTask{ProjectID: pid, Title: "A"})
	_, err := p.Create(ctx, entity.CreateOp{
		Kind: KindTaskDependency,
		Data: map[string]any{
			"task_id":            a.ID,
			"depends_on_task_id": a.ID,
		},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for self-dependency, got %v", err)
	}
}

func TestTaskDependencies_List_RejectsCursor_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProviderFull(t)
	_, err := p.List(context.Background(), entity.ListOp{
		Kind: KindTaskDependency,
		Page: entity.Page{Cursor: "1"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for pagination cursor, got %v", err)
	}
}

func TestReleaseDependencies_List_RejectsCursor_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProviderFull(t)
	_, err := p.List(context.Background(), entity.ListOp{
		Kind: KindReleaseDependency,
		Page: entity.Page{Cursor: "1"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for pagination cursor, got %v", err)
	}
}

func TestTaskDependencies_Update_NotSupported_ReturnsErrServiceUnavailable(t *testing.T) {
	p, _ := newTestProviderFull(t)
	_, err := p.Update(context.Background(), entity.UpdateOp{
		Ref:  entity.Ref{Kind: KindTaskDependency, ID: "x"},
		Data: map[string]any{},
	})
	if !errors.Is(err, apperrors.ErrServiceUnavailable) {
		t.Errorf("expected ErrServiceUnavailable, got %v", err)
	}
}

// --------------------------------------------------------------------
// ReleaseDependencies adapter
// --------------------------------------------------------------------

func TestReleaseDependencies_Create_List_Delete(t *testing.T) {
	p, store := newTestProviderFull(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	a, _ := store.CreateRelease(ctx, model.CreateRelease{ProjectID: pid, Name: "RA"})
	b, _ := store.CreateRelease(ctx, model.CreateRelease{ProjectID: pid, Name: "RB"})

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindReleaseDependency,
		Data: map[string]any{
			"release_id":            a.ID,
			"depends_on_release_id": b.ID,
		},
	})
	if err != nil {
		t.Fatalf("create dep: %v", err)
	}
	if rec.Data["release_id"] != a.ID {
		t.Errorf("create: release_id = %v", rec.Data["release_id"])
	}

	// List by release_id.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindReleaseDependency,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "release_id", Op: entity.OpEqual, Value: a.ID},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("list: got %d, want 1", len(rows))
	}

	// Delete.
	if err := p.Delete(ctx, entity.DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

func TestReleaseDependencies_Create_SelfDep_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProviderFull(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	r, _ := store.CreateRelease(ctx, model.CreateRelease{ProjectID: pid, Name: "R"})
	_, err := p.Create(ctx, entity.CreateOp{
		Kind: KindReleaseDependency,
		Data: map[string]any{
			"release_id":            r.ID,
			"depends_on_release_id": r.ID,
		},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for self-dependency, got %v", err)
	}
}

// --------------------------------------------------------------------
// StatusLog adapter (read-only, populated via task lifecycle transitions)
// --------------------------------------------------------------------

func TestStatusLog_Capabilities_ListOnly(t *testing.T) {
	p, _ := newTestProviderFull(t)
	caps := p.Capabilities(KindStatusLog)
	if !caps.List {
		t.Errorf("status_log Capabilities.List = false; want true")
	}
	if caps.Create || caps.Update || caps.Delete || caps.Get || caps.BatchUpdate || caps.Lifecycle || caps.History {
		t.Errorf("status_log Capabilities: unexpected ops set, got %+v", caps)
	}
}

func TestStatusLog_Create_ReturnsErrServiceUnavailable(t *testing.T) {
	p, _ := newTestProviderFull(t)
	_, err := p.Create(context.Background(), entity.CreateOp{
		Kind: KindStatusLog,
		Data: map[string]any{},
	})
	if !errors.Is(err, apperrors.ErrServiceUnavailable) {
		t.Errorf("expected ErrServiceUnavailable (cap=false), got %v", err)
	}
}

func TestStatusLog_PopulatedByTaskLifecycle(t *testing.T) {
	p, store := newTestProviderFull(t)
	ctx := context.Background()
	pid := seedProject(t, store)

	task, err := p.Create(ctx, entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{"project_id": pid, "title": "T"},
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	// Trigger a claim and complete to populate status_log entries.
	if _, err := p.Transition(ctx, entity.LifecycleOp{
		Ref: task.Ref, Stage: entity.LifecycleStage(model.TaskStatusClaimed),
		Extras: map[string]any{"agent_id": "agent-1"},
	}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: task.Ref, Stage: "in_progress"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Transition(ctx, entity.LifecycleOp{
		Ref: task.Ref, Stage: entity.LifecycleStage(model.TaskStatusCompleted),
		Reason: "done", Extras: map[string]any{"agent_id": "agent-1"},
	}); err != nil {
		t.Fatalf("complete: %v", err)
	}

	// List status_log by task_id; expect the claim, checked work entry and completion.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindStatusLog,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "task_id", Op: entity.OpEqual, Value: task.Ref.ID},
		}},
	})
	if err != nil {
		t.Fatalf("list status_log: %v", err)
	}
	if len(rows) != 3 {
		t.Errorf("status_log: got %d entries, want 3", len(rows))
	}
	// Find the completed transition.
	foundCompleted := false
	for _, r := range rows {
		if r.Data["to_status"] == string(model.TaskStatusCompleted) {
			foundCompleted = true
			if r.Data["changed_by"] != "agent-1" {
				t.Errorf("completed entry: changed_by = %v", r.Data["changed_by"])
			}
			if r.Data["reason"] != "done" {
				t.Errorf("completed entry: reason = %v", r.Data["reason"])
			}
		}
	}
	if !foundCompleted {
		t.Errorf("status_log: no completed-transition entry found")
	}
}

func TestStatusLog_UnknownFilterField_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProviderFull(t)
	_, err := p.List(context.Background(), entity.ListOp{
		Kind: KindStatusLog,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "bogus", Op: entity.OpEqual, Value: "x"},
		}},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for unknown filter field, got %v", err)
	}
}

// --------------------------------------------------------------------
// Full-provider kind enumeration verifies all 11 kinds (5 Core SDLC +
// 3 Audit/Result + 3 Relational) in alphabetical order.
// The count is 11 because status_log is registered as its own Kind
// separately from the lifecycle-bearing kinds.
// --------------------------------------------------------------------

func TestFullProvider_AllElevenKinds(t *testing.T) {
	tmp := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmp, "test.db"), tmp, false)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	taskSvc := service.NewTaskService(service.DepsFromFullStore(store))
	p := NewProvider(Services{
		Projects:            service.NewProjectService(store),
		Epics:               service.NewEpicService(store),
		Journeys:            service.NewJourneyService(store),
		Releases:            service.NewReleaseService(store),
		Tasks:               taskSvc,
		Designs:             service.NewDesignService(store),
		ReviewResults:       service.NewReviewResultService(store),
		Decisions:           service.NewDecisionService(store),
		TaskDependencies:    service.NewTaskDependencyService(store),
		ReleaseDependencies: service.NewReleaseDependencyService(store),
		StatusLogReader:     taskSvc,
	})

	want := []entity.Kind{
		KindDecision,
		KindDesign,
		KindEpic,
		KindJourney,
		KindProject,
		KindRelease,
		KindReleaseDependency,
		KindReviewResult,
		KindStatusLog,
		KindTask,
		KindTaskDependency,
	}
	got := p.Kinds()
	if len(got) != len(want) {
		t.Fatalf("kinds count: got %d (%v), want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("kinds[%d]: got %q, want %q", i, got[i], want[i])
		}
	}
}
