package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestEnsureDefaultBacklog_CreatesPairIdempotently proves a project-only default
// hierarchy is created once, is idempotent across calls (same ids, no duplicate
// rows), and carries the verbatim cloud-parity name/descriptions with
// weft-local-native statuses. Journey.EpicID points at the created epic
// (epic-before-journey ordering satisfied the FK).
func TestEnsureDefaultBacklog_CreatesPairIdempotently(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Backlog defaults"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	res1, err := store.EnsureDefaultBacklog(ctx, project.ID)
	if err != nil {
		t.Fatalf("EnsureDefaultBacklog (first): %v", err)
	}
	res2, err := store.EnsureDefaultBacklog(ctx, project.ID)
	if err != nil {
		t.Fatalf("EnsureDefaultBacklog (second): %v", err)
	}
	if res1 != res2 {
		t.Fatalf("not idempotent: first %+v != second %+v", res1, res2)
	}
	if res1.EpicID == "" || res1.JourneyID == "" {
		t.Fatalf("empty ids returned: %+v", res1)
	}
	// Deterministic ids match the pure functions.
	if want := storage.DefaultBacklogEpicID(project.ID); res1.EpicID != want {
		t.Errorf("epic id = %q, want deterministic %q", res1.EpicID, want)
	}
	if want := storage.DefaultBacklogJourneyID(project.ID); res1.JourneyID != want {
		t.Errorf("journey id = %q, want deterministic %q", res1.JourneyID, want)
	}

	epic, err := store.GetEpic(ctx, res1.EpicID)
	if err != nil {
		t.Fatalf("GetEpic: %v", err)
	}
	if epic.Name != storage.DefaultBacklogName {
		t.Errorf("epic name = %q, want %q", epic.Name, storage.DefaultBacklogName)
	}
	if epic.Description != storage.DefaultBacklogEpicDescription {
		t.Errorf("epic description = %q, want %q", epic.Description, storage.DefaultBacklogEpicDescription)
	}
	if epic.Status != "planned" {
		t.Errorf("epic status = %q, want weft-local-native %q", epic.Status, "planned")
	}
	if epic.ProjectID != project.ID {
		t.Errorf("epic project_id = %q, want %q", epic.ProjectID, project.ID)
	}

	journey, err := store.GetJourney(ctx, res1.JourneyID)
	if err != nil {
		t.Fatalf("GetJourney: %v", err)
	}
	if journey.Name != storage.DefaultBacklogName {
		t.Errorf("journey name = %q, want %q", journey.Name, storage.DefaultBacklogName)
	}
	if journey.Description != storage.DefaultBacklogJourneyDescription {
		t.Errorf("journey description = %q, want %q", journey.Description, storage.DefaultBacklogJourneyDescription)
	}
	if journey.Status != "active" {
		t.Errorf("journey status = %q, want weft-local-native %q", journey.Status, "active")
	}
	if journey.EpicID != res1.EpicID {
		t.Errorf("journey epic_id = %q, want %q (epic-before-journey link)", journey.EpicID, res1.EpicID)
	}

	// Idempotency at the row level: exactly one epic exists under the project
	// after two ensure calls (no duplicate pair).
	epics, err := store.ListEpics(ctx, storage.EpicFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatalf("ListEpics: %v", err)
	}
	if len(epics) != 1 {
		t.Fatalf("expected exactly 1 epic after two ensures, got %d", len(epics))
	}
}

// TestEnsureDefaultBacklog_MissingProject proves the default-epic insert fails
// closed with model.ErrNotFound when the project does not exist (the epics
// project_id FK guard). This also indirectly proves epic-before-journey: the
// epic is attempted first, so a bad project trips here before any journey write.
func TestEnsureDefaultBacklog_MissingProject(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	_, err := store.EnsureDefaultBacklog(ctx, "0000000000000000")
	if !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("EnsureDefaultBacklog(missing project) error = %v, want model.ErrNotFound", err)
	}
	// Nothing was persisted (the failed epic insert rolled back).
	if _, err := store.GetJourney(ctx, storage.DefaultBacklogJourneyID("0000000000000000")); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("a journey was created despite the missing project: err = %v", err)
	}
}

// TestEnsureDefaultBacklog_EmptyProject proves empty input is rejected loudly
// rather than creating an orphan hierarchy under "".
func TestEnsureDefaultBacklog_EmptyProject(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	if _, err := store.EnsureDefaultBacklog(ctx, ""); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("EnsureDefaultBacklog(\"\") error = %v, want model.ErrInvalid", err)
	}
}

// TestEnsureDefaultBacklog_CrossConnectionIdempotent proves the INSERT ...
// ON CONFLICT(id) DO NOTHING path converges across SEPARATE connections to the
// same database (the multi-process case: CLI + daemon on one .weft/sdlc.db).
// A second connection's ensure for the same project returns the same ids with
// no primary-key-clash error and creates no duplicate epic. Under the previous
// check-then-insert this second write would collide instead of no-op'ing.
func TestEnsureDefaultBacklog_CrossConnectionIdempotent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "shared.db")

	s1, err := New(path, dir, false)
	if err != nil {
		t.Fatalf("New (conn 1): %v", err)
	}
	t.Cleanup(func() { _ = s1.Close() })
	project, err := s1.CreateProject(ctx, model.CreateProject{Name: "Shared"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	r1, err := s1.EnsureDefaultBacklog(ctx, project.ID)
	if err != nil {
		t.Fatalf("EnsureDefaultBacklog (conn 1): %v", err)
	}

	s2, err := New(path, dir, false)
	if err != nil {
		t.Fatalf("New (conn 2): %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	r2, err := s2.EnsureDefaultBacklog(ctx, project.ID)
	if err != nil {
		t.Fatalf("EnsureDefaultBacklog (conn 2): %v", err)
	}
	if r1 != r2 {
		t.Fatalf("cross-connection ids differ: %+v vs %+v", r1, r2)
	}
	epics, err := s2.ListEpics(ctx, storage.EpicFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatalf("ListEpics: %v", err)
	}
	if len(epics) != 1 {
		t.Fatalf("expected exactly 1 default epic across connections, got %d", len(epics))
	}
}
