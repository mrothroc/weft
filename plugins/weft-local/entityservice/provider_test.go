package entityservice

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newTestProvider sets up an entityservice.Provider backed by a fresh
// SQLite store. It returns the Provider, the underlying store (for direct
// fixture setup), and an automatic Cleanup hook for the store.
func newTestProvider(t *testing.T) (*Provider, *pluginsqlite.SQLiteStore) {
	t.Helper()
	tmp := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmp, "test.db"), tmp, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	provider := NewProvider(Services{
		Projects: service.NewProjectService(store),
		Epics:    service.NewEpicService(store),
		Journeys: service.NewJourneyService(store),
		Releases: service.NewReleaseService(store),
		Tasks:    service.NewTaskService(service.DepsFromFullStore(store)),
	})
	return provider, store
}

// seedProject is a fixture helper: returns a created project ID.
func seedProject(t *testing.T, store *pluginsqlite.SQLiteStore) string {
	t.Helper()
	p, err := store.CreateProject(context.Background(), model.CreateProject{Name: "Test Project"})
	if err != nil {
		t.Fatalf("seeding project: %v", err)
	}
	return p.ID
}

func TestProvider_Kinds(t *testing.T) {
	p, _ := newTestProvider(t)
	kinds := p.Kinds()
	want := []entity.Kind{KindEpic, KindJourney, KindProject, KindRelease, KindTask}
	if len(kinds) != len(want) {
		t.Fatalf("kinds count: got %v, want %v", kinds, want)
	}
	for i, k := range want {
		if kinds[i] != k {
			t.Errorf("kinds[%d]: got %q, want %q", i, kinds[i], k)
		}
	}
}

func TestProvider_Capabilities_UnknownKind(t *testing.T) {
	p, _ := newTestProvider(t)
	caps := p.Capabilities("nonexistent")
	if caps != (entity.Capabilities{}) {
		t.Errorf("expected zero Capabilities for unknown kind, got %+v", caps)
	}
}

func TestProvider_Create_UnknownKind_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.Create(context.Background(), entity.CreateOp{Kind: "ghost", Data: map[string]any{}})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for unknown kind, got %v", err)
	}
}

// --------------------------------------------------------------------
// Projects adapter — covers Create, Get, List, Update, Delete + sentinels
// --------------------------------------------------------------------

func TestProjects_CRUD_RoundTrip(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()

	// Create.
	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{
			"name":        "Alpha",
			"description": "test project",
			"status":      "active",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Ref.Kind != KindProject || rec.Ref.ID == "" {
		t.Fatalf("create returned bad Ref: %+v", rec.Ref)
	}
	if rec.Data["name"] != "Alpha" {
		t.Errorf("create data: name = %v", rec.Data["name"])
	}
	if rec.Version == "" {
		t.Errorf("create: expected non-empty Version (OCC token)")
	}

	// Get.
	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Data["name"] != "Alpha" {
		t.Errorf("get data: name = %v", got.Data["name"])
	}

	// Update.
	newDesc := "updated description"
	updated, err := p.Update(ctx, entity.UpdateOp{
		Ref: rec.Ref,
		Data: map[string]any{
			"description": newDesc,
		},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Data["description"] != newDesc {
		t.Errorf("update data: description = %v", updated.Data["description"])
	}

	// List.
	rows, err := p.List(ctx, entity.ListOp{Kind: KindProject})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) == 0 {
		t.Errorf("list: expected at least 1 row")
	}

	// Delete.
	if err := p.Delete(ctx, entity.DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// Get after delete -> ErrNotFound.
	_, err = p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("get after delete: expected ErrNotFound, got %v", err)
	}
}

func TestProjects_Create_MissingName_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.Create(context.Background(), entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{"description": "no name"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestProjects_Update_NotFound_ReturnsErrNotFound(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.Update(context.Background(), entity.UpdateOp{
		Ref:  entity.Ref{Kind: KindProject, ID: "nonexistent"},
		Data: map[string]any{"description": "x"},
	})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestProjects_Update_BadStatus_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProvider(t)
	pid := seedProject(t, store)
	_, err := p.Update(context.Background(), entity.UpdateOp{
		Ref:  entity.Ref{Kind: KindProject, ID: pid},
		Data: map[string]any{"status": "not-a-valid-status"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestProjects_Delete_NotFound_ReturnsErrNotFound(t *testing.T) {
	p, _ := newTestProvider(t)
	err := p.Delete(context.Background(), entity.DeleteOp{Ref: entity.Ref{Kind: KindProject, ID: "ghost"}})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestProjects_List_FilterByStatus(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	a, _ := store.CreateProject(ctx, model.CreateProject{Name: "A", Status: "active"})
	b, _ := store.CreateProject(ctx, model.CreateProject{Name: "B", Status: "archived"})
	_ = a
	_ = b

	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindProject,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "status", Op: entity.OpEqual, Value: "archived"},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, r := range rows {
		if r.Data["status"] != "archived" {
			t.Errorf("list filter status: got %v in row %v", r.Data["status"], r.Ref.ID)
		}
	}
}

func TestProjects_List_UnknownFilterField_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.List(context.Background(), entity.ListOp{
		Kind: KindProject,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "bogus_field", Op: entity.OpEqual, Value: "x"},
		}},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for unknown filter field, got %v", err)
	}
}

func TestProjects_Update_MalformedOCC_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProvider(t)
	pid := seedProject(t, store)
	_, err := p.Update(context.Background(), entity.UpdateOp{
		Ref:            entity.Ref{Kind: KindProject, ID: pid},
		Data:           map[string]any{"description": "x"},
		IfMatchVersion: "not-a-timestamp",
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for malformed if_match_version, got %v", err)
	}
}

// TestProjects_Priority_CreateRoundTrip is the regression test for the
// silent-data-loss bug where `priority` was accepted at the create boundary
// but dropped before storage (model.Project had no Priority field; projects
// table had no priority column; projectToRecord omitted it from Data). The
// fix wires priority end-to-end so create→get returns the supplied value.
func TestProjects_Priority_CreateRoundTrip(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{
			"name":     "Priority Alpha",
			"priority": "high",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := rec.Data["priority"]; got != "high" {
		t.Errorf("create record: priority = %v (want %q)", got, "high")
	}

	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if v := got.Data["priority"]; v != "high" {
		t.Errorf("get record: priority = %v (want %q)", v, "high")
	}
}

// TestProjects_Priority_CreateDefaultsToMedium asserts the storage default
// surfaces when priority is omitted, matching task priority semantics.
func TestProjects_Priority_CreateDefaultsToMedium(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{"name": "Default Priority"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := rec.Data["priority"]; got != "medium" {
		t.Errorf("create record: priority = %v (want %q)", got, "medium")
	}
}

// TestProjects_Priority_UpdateRoundTrip is the regression test for the
// related bug where the update path did not expose priority at all
// (model.UpdateProject had no Priority field; the adapter didn't extract it).
// The fix wires update→get so a priority change persists.
func TestProjects_Priority_UpdateRoundTrip(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{
			"name":     "Update Target",
			"priority": "low",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	updated, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"priority": "critical"},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := updated.Data["priority"]; got != "critical" {
		t.Errorf("update record: priority = %v (want %q)", got, "critical")
	}

	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if v := got.Data["priority"]; v != "critical" {
		t.Errorf("get record: priority = %v (want %q)", v, "critical")
	}
}

// TestProjects_Create_BadPriority_ReturnsErrInvalid asserts the storage CHECK
// constraint surfaces as ErrInvalid for unsupported priority values.
func TestProjects_Create_BadPriority_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.Create(context.Background(), entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{
			"name":     "Bad",
			"priority": "urgent",
		},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for bogus priority, got %v", err)
	}
}

// TestProjects_Update_BadPriority_ReturnsErrInvalid asserts unsupported
// priority values are rejected by the service-layer validator on update.
func TestProjects_Update_BadPriority_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProvider(t)
	pid := seedProject(t, store)
	_, err := p.Update(context.Background(), entity.UpdateOp{
		Ref:  entity.Ref{Kind: KindProject, ID: pid},
		Data: map[string]any{"priority": "urgent"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for bogus priority, got %v", err)
	}
}

// TestProjects_ProcessName_CreateRoundTrip is the regression test for
// the silent-data-loss bug where `process_name` was accepted at the create
// boundary but dropped before storage (plugin model.Project had no
// ProcessName field; plugin projects table had no process_name column;
// projectToRecord omitted it from Data). The fix wires process_name
// end-to-end so create→get returns the supplied value, and the resolver
// can pick the per-project process at claim time.
func TestProjects_ProcessName_CreateRoundTrip(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{
			"name":         "ProcessName Alpha",
			"process_name": "simple-pipeline",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := rec.Data["process_name"]; got != "simple-pipeline" {
		t.Errorf("create record: process_name = %v (want %q)", got, "simple-pipeline")
	}

	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if v := got.Data["process_name"]; v != "simple-pipeline" {
		t.Errorf("get record: process_name = %v (want %q)", v, "simple-pipeline")
	}
}

// TestProjects_ProcessName_UpdateRoundTrip is the regression test for
// the related bug where the update path did not expose process_name at
// all (plugin model.UpdateProject had no ProcessName field; the adapter
// didn't extract it). The fix wires update→get so a process_name change
// persists.
//
// nolint:dupl // Intentional pair with TestProjects_Priority_UpdateRoundTrip:
// each pins a different phantom-field regression (priority / process_name)
// for the same projects.update payload path. Refactoring into a table-driven
// shape would obscure the per-field regression diagnostic and the
// per-field code lineage in `git blame`.
func TestProjects_ProcessName_UpdateRoundTrip(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{
			"name":         "ProcessName Update Target",
			"process_name": "alpha",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	updated, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"process_name": "beta"},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := updated.Data["process_name"]; got != "beta" {
		t.Errorf("update record: process_name = %v (want %q)", got, "beta")
	}

	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if v := got.Data["process_name"]; v != "beta" {
		t.Errorf("get record: process_name = %v (want %q)", v, "beta")
	}
}

// --------------------------------------------------------------------
// Epics adapter
// --------------------------------------------------------------------

func TestEpics_CRUD_RoundTrip(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindEpic,
		Data: map[string]any{
			"project_id":  pid,
			"name":        "Epic A",
			"description": "desc",
			"priority":    3,
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Ref.Kind != KindEpic {
		t.Fatalf("create returned bad kind: %v", rec.Ref.Kind)
	}
	if rec.Data["priority"] != 3 {
		t.Errorf("create data: priority = %v (want 3)", rec.Data["priority"])
	}

	// Get.
	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Data["name"] != "Epic A" {
		t.Errorf("get: name = %v", got.Data["name"])
	}

	// Update.
	newName := "Epic A Renamed"
	updated, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"name": newName},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Data["name"] != newName {
		t.Errorf("update: name = %v", updated.Data["name"])
	}

	// List filter project_id.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindEpic,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) == 0 {
		t.Errorf("list: expected at least 1 row")
	}

	// Delete.
	if err := p.Delete(ctx, entity.DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	_, err = p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("get after delete: expected ErrNotFound, got %v", err)
	}
}

func TestEpics_Get_NotFound_ReturnsErrNotFound(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: KindEpic, ID: "ghost"}})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// --------------------------------------------------------------------
// Journeys adapter
// --------------------------------------------------------------------

func TestJourneys_CRUD_RoundTrip(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	epic, _ := store.CreateEpic(ctx, model.CreateEpic{ProjectID: pid, Name: "E"})

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindJourney,
		Data: map[string]any{
			"epic_id":     epic.ID,
			"name":        "J",
			"description": "d",
			"priority":    2,
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Data["epic_id"] != epic.ID {
		t.Errorf("create: epic_id = %v", rec.Data["epic_id"])
	}

	// Update.
	if _, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"name": "J2"},
	}); err != nil {
		t.Fatalf("update: %v", err)
	}

	// List filter epic_id.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindJourney,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "epic_id", Op: entity.OpEqual, Value: epic.ID},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("list: got %d rows, want 1", len(rows))
	}

	// Delete.
	if err := p.Delete(ctx, entity.DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

// --------------------------------------------------------------------
// Releases adapter
// --------------------------------------------------------------------

func TestReleases_CRUD_RoundTrip(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindRelease,
		Data: map[string]any{
			"project_id":  pid,
			"name":        "R1",
			"description": "release one",
			"labels":      []string{"alpha", "beta"},
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	labels, ok := rec.Data["labels"].([]string)
	if !ok || len(labels) != 2 {
		t.Errorf("create: labels = %v", rec.Data["labels"])
	}

	// Update with status change.
	if _, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"status": "in_progress"},
	}); err != nil {
		t.Fatalf("update status: %v", err)
	}

	// List filter project_id + status.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindRelease,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
			{Field: "status", Op: entity.OpEqual, Value: "in_progress"},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Errorf("list: got %d rows, want 1", len(rows))
	}

	// Delete.
	if err := p.Delete(ctx, entity.DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

// --------------------------------------------------------------------
// Tasks adapter — covers OCC + lifecycle (Claim/Release/Complete) +
// sentinel round-trips.
// --------------------------------------------------------------------

func TestTasks_CRUD_RoundTrip(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{
			"project_id":  pid,
			"title":       "T1",
			"description": "desc",
			"priority":    "high",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Data["status"] != string(model.TaskStatusTodo) {
		t.Errorf("create: status = %v", rec.Data["status"])
	}
	if rec.Lifecycle != entity.LifecycleStage(model.TaskStatusTodo) {
		t.Errorf("create: Lifecycle = %v", rec.Lifecycle)
	}

	// Get.
	got, err := p.Get(ctx, entity.GetOp{Ref: rec.Ref})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Data["title"] != "T1" {
		t.Errorf("get: title = %v", got.Data["title"])
	}

	// Update title.
	newTitle := "T1 updated"
	updated, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"title": newTitle},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Data["title"] != newTitle {
		t.Errorf("update: title = %v", updated.Data["title"])
	}

	// List filter project_id + status=todo.
	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindTask,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
			{Field: "status", Op: entity.OpEqual, Value: "todo"},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) == 0 {
		t.Errorf("list: expected at least 1 row")
	}
}

func TestTasks_Create_MissingProjectID_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.Create(context.Background(), entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{"title": "T1"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestTasks_Lifecycle_ClaimComplete(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)

	// Create task.
	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{"project_id": pid, "title": "T-claim"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Claim.
	claimed, err := p.Transition(ctx, entity.LifecycleOp{
		Ref:    rec.Ref,
		Stage:  entity.LifecycleStage(model.TaskStatusClaimed),
		Extras: map[string]any{"agent_id": "agent-1"},
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if claimed.Data["claimed_by"] != "agent-1" {
		t.Errorf("claim: claimed_by = %v", claimed.Data["claimed_by"])
	}

	if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: rec.Ref, Stage: "in_progress"}); err != nil {
		t.Fatal(err)
	}
	// Complete.
	done, err := p.Transition(ctx, entity.LifecycleOp{
		Ref:    rec.Ref,
		Stage:  entity.LifecycleStage(model.TaskStatusCompleted),
		Reason: "all done",
		Extras: map[string]any{"agent_id": "agent-1"},
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if done.Data["status"] != string(model.TaskStatusCompleted) {
		t.Errorf("complete: status = %v", done.Data["status"])
	}
}

func TestTasks_Lifecycle_ClaimMissingAgentID_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	rec, _ := p.Create(ctx, entity.CreateOp{
		Kind: KindTask, Data: map[string]any{"project_id": pid, "title": "T"},
	})
	_, err := p.Transition(ctx, entity.LifecycleOp{
		Ref:   rec.Ref,
		Stage: entity.LifecycleStage(model.TaskStatusClaimed),
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestTasks_Lifecycle_InvalidTransition_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	rec, _ := p.Create(ctx, entity.CreateOp{
		Kind: KindTask, Data: map[string]any{"project_id": pid, "title": "T"},
	})

	_, err := p.Transition(ctx, entity.LifecycleOp{
		Ref:    rec.Ref,
		Stage:  entity.LifecycleStage(model.TaskStatusCompleted),
		Reason: "cannot complete directly from todo",
		Extras: map[string]any{"agent_id": "agent-1"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for illegal lifecycle transition, got %v", err)
	}
}

func TestTasks_Lifecycle_Release(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	rec, _ := p.Create(ctx, entity.CreateOp{
		Kind: KindTask, Data: map[string]any{"project_id": pid, "title": "T"},
	})

	// Claim then release.
	if _, err := p.Transition(ctx, entity.LifecycleOp{
		Ref: rec.Ref, Stage: entity.LifecycleStage(model.TaskStatusClaimed),
		Extras: map[string]any{"agent_id": "agent-1"},
	}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	released, err := p.Transition(ctx, entity.LifecycleOp{
		Ref: rec.Ref, Stage: entity.LifecycleStage(model.TaskStatusTodo),
		Reason: "yielding",
		Extras: map[string]any{"agent_id": "agent-1"},
	})
	if err != nil {
		t.Fatalf("release: %v", err)
	}
	if released.Data["status"] != string(model.TaskStatusTodo) {
		t.Errorf("release: status = %v", released.Data["status"])
	}
	if released.Data["claimed_by"] != "" {
		t.Errorf("release: expected empty claimed_by, got %v", released.Data["claimed_by"])
	}
}

func TestTasks_Update_ClearReleaseIDWithEmptyString(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	r, _ := store.CreateRelease(ctx, model.CreateRelease{ProjectID: pid, Name: "R"})

	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{
			"project_id": pid,
			"release_id": r.ID,
			"title":      "T-clear",
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Data["release_id"] != r.ID {
		t.Fatalf("precondition release_id = %v, want %q", rec.Data["release_id"], r.ID)
	}

	updated, err := p.Update(ctx, entity.UpdateOp{
		Ref:  rec.Ref,
		Data: map[string]any{"release_id": ""},
	})
	if err != nil {
		t.Fatalf("clear release_id: %v", err)
	}
	if got := updated.Data["release_id"]; got != "" {
		t.Errorf("release_id after clear = %v, want empty string", got)
	}
}

func TestTasks_OCC_ConcurrentClaim_ExactlyOneWins(t *testing.T) {
	// 10 parallel claim attempts on the same task; exactly 1 should
	// succeed and the others must get ErrConflict (or one of the legacy
	// model-error wraps that still resolves to ErrConflict).
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	rec, _ := p.Create(ctx, entity.CreateOp{
		Kind: KindTask, Data: map[string]any{"project_id": pid, "title": "T-race"},
	})

	const N = 10
	var wg sync.WaitGroup
	var success int32
	var conflicts int32
	other := make(chan error, N)

	wg.Add(N)
	for i := 0; i < N; i++ {
		i := i
		go func() {
			defer wg.Done()
			_, err := p.Transition(ctx, entity.LifecycleOp{
				Ref:   rec.Ref,
				Stage: entity.LifecycleStage(model.TaskStatusClaimed),
				Extras: map[string]any{
					"agent_id": "agent-" + string(rune('A'+i)),
				},
			})
			switch {
			case err == nil:
				atomic.AddInt32(&success, 1)
			case errors.Is(err, apperrors.ErrConflict):
				atomic.AddInt32(&conflicts, 1)
			default:
				other <- err
			}
		}()
	}
	wg.Wait()
	close(other)

	for err := range other {
		t.Logf("unexpected error class: %v", err)
	}

	if got := atomic.LoadInt32(&success); got != 1 {
		t.Errorf("OCC: expected exactly 1 success, got %d", got)
	}
	if got := atomic.LoadInt32(&conflicts); got != N-1 {
		t.Errorf("OCC: expected %d ErrConflict, got %d", N-1, got)
	}
}

func TestTasks_OCC_UpdateWithStaleVersion_ReturnsErrConflict(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	rec, _ := p.Create(ctx, entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{"project_id": pid, "title": "T-occ"},
	})
	staleVersion := rec.Version

	// First update succeeds and bumps version.
	if _, err := p.Update(ctx, entity.UpdateOp{
		Ref:            rec.Ref,
		Data:           map[string]any{"title": "round 1"},
		IfMatchVersion: staleVersion,
	}); err != nil {
		t.Fatalf("update 1: %v", err)
	}

	// Second update with the stale version must conflict.
	_, err := p.Update(ctx, entity.UpdateOp{
		Ref:            rec.Ref,
		Data:           map[string]any{"title": "round 2"},
		IfMatchVersion: staleVersion,
	})
	if !errors.Is(err, apperrors.ErrConflict) {
		t.Errorf("expected ErrConflict on stale OCC, got %v", err)
	}
}

func TestTasks_Delete_NotFound_ReturnsErrNotFound(t *testing.T) {
	p, _ := newTestProvider(t)
	err := p.Delete(context.Background(), entity.DeleteOp{Ref: entity.Ref{Kind: KindTask, ID: "ghost"}})
	if !errors.Is(err, apperrors.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestProvider_BatchUpdate_TaskOnlyCapabilityAcrossKinds(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	for i := 0; i < 2; i++ {
		_, _ = p.Create(ctx, entity.CreateOp{
			Kind: KindTask,
			Data: map[string]any{
				"project_id": pid,
				"title":      "T" + string(rune('1'+i)),
				"priority":   "high",
			},
		})
	}

	_, err := p.BatchUpdate(ctx, entity.BatchUpdateOp{
		Kind: KindProject,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "status", Op: entity.OpEqual, Value: "active"},
		}},
		Data: map[string]any{"priority": "low"},
	})
	if !errors.Is(err, apperrors.ErrServiceUnavailable) {
		t.Fatalf("project batch update: expected ErrServiceUnavailable, got %v", err)
	}

	n, err := p.BatchUpdate(ctx, entity.BatchUpdateOp{
		Kind: KindTask,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
		}},
		Data: map[string]any{"priority": "low"},
	})
	if err != nil {
		t.Fatalf("task batch update: %v", err)
	}
	if n != 2 {
		t.Errorf("task batch update affected %d, want 2", n)
	}
}

func TestTasks_BatchUpdate_RejectsEmptyFilter_ReturnsErrInvalid(t *testing.T) {
	p, _ := newTestProvider(t)
	_, err := p.BatchUpdate(context.Background(), entity.BatchUpdateOp{
		Kind:   KindTask,
		Filter: entity.Filter{},
		Data:   map[string]any{"priority": "low"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestTasks_BatchUpdate_PriorityOnly(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	r, _ := store.CreateRelease(ctx, model.CreateRelease{ProjectID: pid, Name: "R"})
	for i := 0; i < 3; i++ {
		_, _ = p.Create(ctx, entity.CreateOp{
			Kind: KindTask,
			Data: map[string]any{
				"project_id": pid,
				"release_id": r.ID,
				"title":      "T" + string(rune('1'+i)),
				"priority":   "high",
			},
		})
	}
	n, err := p.BatchUpdate(ctx, entity.BatchUpdateOp{
		Kind: KindTask,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "release_id", Op: entity.OpEqual, Value: r.ID},
		}},
		Data: map[string]any{"priority": "low"},
	})
	if err != nil {
		t.Fatalf("batch update: %v", err)
	}
	if n != 3 {
		t.Errorf("batch update: affected %d, want 3", n)
	}
}

// --------------------------------------------------------------------
// Payload round-trip tests
// --------------------------------------------------------------------

func TestPayload_RoundTrip_Task(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)

	originalPayload := map[string]any{
		"project_id":          pid,
		"title":               "Round Trip",
		"description":         "this is a test",
		"acceptance_criteria": "AC string",
		"priority":            "critical",
		"assigned_to":         "agent-x",
		"estimated_hours":     2.5,
	}
	rec, err := p.Create(ctx, entity.CreateOp{Kind: KindTask, Data: originalPayload})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Confirm every input key flows back through Data.
	for k, v := range originalPayload {
		if got, ok := rec.Data[k]; !ok {
			t.Errorf("payload key %q missing in returned Record.Data", k)
		} else if got != v {
			// Estimated hours: float64 may compare equal here directly.
			t.Errorf("payload key %q: got %v, want %v", k, got, v)
		}
	}
}

func TestPayload_BadType_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProvider(t)
	pid := seedProject(t, store)
	_, err := p.Create(context.Background(), entity.CreateOp{
		Kind: KindTask,
		Data: map[string]any{
			"project_id": pid,
			"title":      123, // wrong type — should be string
		},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for wrong-type payload, got %v", err)
	}
}

// --------------------------------------------------------------------
// Nil-services / unregistered-kind behavior
// --------------------------------------------------------------------

func TestList_PageCursorOffset(t *testing.T) {
	p, store := newTestProvider(t)
	ctx := context.Background()
	pid := seedProject(t, store)
	// Seed 5 tasks.
	for i := 0; i < 5; i++ {
		_, _ = p.Create(ctx, entity.CreateOp{
			Kind: KindTask,
			Data: map[string]any{
				"project_id": pid,
				"title":      "T" + string(rune('0'+i)),
			},
		})
	}
	// Page 1: first 2.
	page1, err := p.List(ctx, entity.ListOp{
		Kind: KindTask,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
		}},
		Page: entity.Page{Limit: 2, Cursor: ""},
	})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if len(page1) != 2 {
		t.Errorf("page 1: got %d, want 2", len(page1))
	}
	// Page 2: offset 2.
	page2, err := p.List(ctx, entity.ListOp{
		Kind: KindTask,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
		}},
		Page: entity.Page{Limit: 2, Cursor: "2"},
	})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(page2) != 2 {
		t.Errorf("page 2: got %d, want 2", len(page2))
	}
	if page1[0].Ref.ID == page2[0].Ref.ID {
		t.Errorf("page 2 did not advance: first ID matches page 1")
	}
}

func TestList_MalformedCursor_ReturnsErrInvalid(t *testing.T) {
	p, store := newTestProvider(t)
	pid := seedProject(t, store)
	_, err := p.List(context.Background(), entity.ListOp{
		Kind: KindTask,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "project_id", Op: entity.OpEqual, Value: pid},
		}},
		Page: entity.Page{Cursor: "not-a-number"},
	})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for malformed cursor, got %v", err)
	}
}

func TestNewProvider_NilService_DoesNotRegisterKind(t *testing.T) {
	tmp := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmp, "test.db"), tmp, false)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Only Projects wired.
	p := NewProvider(Services{Projects: service.NewProjectService(store)})

	kinds := p.Kinds()
	if len(kinds) != 1 || kinds[0] != KindProject {
		t.Errorf("kinds: got %v, want [project]", kinds)
	}
	if !p.Capabilities(KindProject).Create {
		t.Errorf("KindProject Capabilities.Create = false; want true")
	}
	if p.Capabilities(KindTask) != (entity.Capabilities{}) {
		t.Errorf("unregistered KindTask Capabilities = %+v; want zero", p.Capabilities(KindTask))
	}

	_, err = p.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: KindTask, ID: "x"}})
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected ErrInvalid for unregistered kind, got %v", err)
	}
}
