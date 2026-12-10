package service

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestCreate_ProjectOnly_AttachesDefaultBacklog is the core regression: a
// project-only create (no journey) must no longer yield a journey-less task. The
// task is attached to the project's deterministic default
// "Backlog" journey (and epic), so it exports with a journey and migrates
// cleanly instead of being silently dropped.
func TestCreate_ProjectOnly_AttachesDefaultBacklog(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "no journey supplied"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if task.JourneyID == "" {
		t.Fatal("project-only create left the task journey-less (the bug)")
	}
	if task.EpicID == "" {
		t.Fatal("project-only create left the task epic-less")
	}
	if want := storage.DefaultBacklogJourneyID(projectID); task.JourneyID != want {
		t.Errorf("task journey_id = %q, want default %q", task.JourneyID, want)
	}
	if want := storage.DefaultBacklogEpicID(projectID); task.EpicID != want {
		t.Errorf("task epic_id = %q, want default %q", task.EpicID, want)
	}
	journey, err := store.GetJourney(ctx, task.JourneyID)
	if err != nil {
		t.Fatalf("GetJourney: %v", err)
	}
	if journey.Name != storage.DefaultBacklogName {
		t.Errorf("attached journey name = %q, want %q", journey.Name, storage.DefaultBacklogName)
	}
}

// TestCreate_ProjectOnly_RepeatReusesSameJourney proves the default hierarchy is
// created once: two project-only creates share the same default journey and only
// one Backlog epic exists (idempotent, no per-task duplication).
func TestCreate_ProjectOnly_RepeatReusesSameJourney(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	t1, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "first"})
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	t2, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "second"})
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if t1.JourneyID != t2.JourneyID {
		t.Errorf("two project-only creates got different journeys: %q vs %q", t1.JourneyID, t2.JourneyID)
	}
	epics, err := store.ListEpics(ctx, storage.EpicFilter{ProjectID: projectID})
	if err != nil {
		t.Fatalf("ListEpics: %v", err)
	}
	if len(epics) != 1 {
		t.Fatalf("expected exactly 1 (default) epic, got %d", len(epics))
	}
}

// TestCreate_ExplicitJourney_NoDefaultCreated proves the fix is scoped to the
// journey-empty case: when a journey is supplied, the task attaches to it and NO
// default Backlog hierarchy is materialized.
func TestCreate_ExplicitJourney_NoDefaultCreated(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	epic, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: projectID, Name: "Real Epic"})
	if err != nil {
		t.Fatalf("CreateEpic: %v", err)
	}
	journey, err := store.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "Real Journey"})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, JourneyID: journey.ID, Title: "explicit journey"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if task.JourneyID != journey.ID {
		t.Errorf("task journey_id = %q, want the supplied %q", task.JourneyID, journey.ID)
	}
	if task.EpicID != epic.ID {
		t.Errorf("task epic_id = %q, want journey's epic %q", task.EpicID, epic.ID)
	}
	// No default Backlog journey/epic should have been created.
	if _, err := store.GetJourney(ctx, storage.DefaultBacklogJourneyID(projectID)); err == nil {
		t.Error("a default Backlog journey was created for an explicit-journey task")
	}
	if _, err := store.GetEpic(ctx, storage.DefaultBacklogEpicID(projectID)); err == nil {
		t.Error("a default Backlog epic was created for an explicit-journey task")
	}
}
