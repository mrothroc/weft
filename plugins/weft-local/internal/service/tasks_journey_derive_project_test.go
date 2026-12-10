package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestCreate_JourneyOnly_DerivesProjectFromJourney is the core regression: a
// create that supplies only a journey_id (no project_id) must succeed, because a
// journey uniquely determines its owning project via journey -> epic -> project.
// The user should not have to repeat a value the system can resolve itself.
func TestCreate_JourneyOnly_DerivesProjectFromJourney(t *testing.T) {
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

	// Only the journey is supplied — no ProjectID.
	task, err := svc.Create(ctx, model.CreateTask{JourneyID: journey.ID, Title: "journey only"})
	if err != nil {
		t.Fatalf("Create with journey_id only should succeed (project derivable), got: %v", err)
	}
	if task.ProjectID != projectID {
		t.Errorf("task project_id = %q, want derived %q", task.ProjectID, projectID)
	}
	if task.JourneyID != journey.ID {
		t.Errorf("task journey_id = %q, want the supplied %q", task.JourneyID, journey.ID)
	}
	if task.EpicID != epic.ID {
		t.Errorf("task epic_id = %q, want journey's epic %q", task.EpicID, epic.ID)
	}
}

func TestCreate_ProjectAndJourney_MismatchRejected(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	epic, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: projectID, Name: "Journey Epic"})
	if err != nil {
		t.Fatalf("CreateEpic: %v", err)
	}
	journey, err := store.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "Journey"})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}
	otherProject, err := store.CreateProject(ctx, model.CreateProject{Name: "Other Project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	_, err = svc.Create(ctx, model.CreateTask{ProjectID: otherProject.ID, JourneyID: journey.ID, Title: "mismatch"})
	if err == nil {
		t.Fatal("Create with a mismatched project_id and journey_id should fail")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("error = %v, want wrapping model.ErrInvalid", err)
	}
	for _, want := range []string{projectID, otherProject.ID, journey.ID, "does not match"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err.Error(), want)
		}
	}
}

func TestCreate_ProjectAndJourney_MatchSucceeds(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	epic, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: projectID, Name: "Journey Epic"})
	if err != nil {
		t.Fatalf("CreateEpic: %v", err)
	}
	journey, err := store.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "Journey"})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, JourneyID: journey.ID, Title: "match"})
	if err != nil {
		t.Fatalf("Create with matching project_id and journey_id should succeed, got: %v", err)
	}
	if task.ProjectID != projectID {
		t.Errorf("task project_id = %q, want %q", task.ProjectID, projectID)
	}
	if task.JourneyID != journey.ID {
		t.Errorf("task journey_id = %q, want %q", task.JourneyID, journey.ID)
	}
	if task.EpicID != epic.ID {
		t.Errorf("task epic_id = %q, want %q", task.EpicID, epic.ID)
	}
}

func TestCreate_EpicLessJourney_WithProjectID_Succeeds(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	journey, err := store.CreateJourney(ctx, model.CreateJourney{Name: "Orphan"})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}
	if journey.EpicID != "" {
		t.Fatalf("expected an epic-less journey, got epic_id %q", journey.EpicID)
	}

	task, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, JourneyID: journey.ID, Title: "epicless + project"})
	if err != nil {
		t.Fatalf("Create with an epic-less journey and project_id should succeed, got: %v", err)
	}
	if task.ProjectID != projectID {
		t.Errorf("task project_id = %q, want %q", task.ProjectID, projectID)
	}
	if task.JourneyID != journey.ID {
		t.Errorf("task journey_id = %q, want %q", task.JourneyID, journey.ID)
	}
}

// TestCreate_JourneyOnly_ExplicitEpicPreserved proves derivation fills the
// project without clobbering an explicitly supplied epic_id.
func TestCreate_JourneyOnly_ExplicitEpicPreserved(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	epic, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: projectID, Name: "Journey Epic"})
	if err != nil {
		t.Fatalf("CreateEpic: %v", err)
	}
	journey, err := store.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "Real Journey"})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}

	task, err := svc.Create(ctx, model.CreateTask{JourneyID: journey.ID, EpicID: epic.ID, Title: "journey + explicit epic"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if task.ProjectID != projectID {
		t.Errorf("task project_id = %q, want derived %q", task.ProjectID, projectID)
	}
	if task.EpicID != epic.ID {
		t.Errorf("task epic_id = %q, want explicit %q", task.EpicID, epic.ID)
	}
}

// TestCreate_JourneyOnly_EpicLessJourney_ExplainsWhyProjectUnderivable covers
// the one case where the project is genuinely underivable: a journey with no
// epic (epic_id NULL) does not link to a project, so project_id remains
// required and the create fails with a specific error that names the journey
// and explains it has no epic, rather than the generic "project_id is required"
// or silently mis-attributing the task.
func TestCreate_JourneyOnly_EpicLessJourney_ExplainsWhyProjectUnderivable(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)

	// An epic-less journey (empty EpicID is stored as NULL).
	journey, err := store.CreateJourney(ctx, model.CreateJourney{Name: "Orphan Journey"})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}
	if journey.EpicID != "" {
		t.Fatalf("expected an epic-less journey, got epic_id %q", journey.EpicID)
	}

	_, err = svc.Create(ctx, model.CreateTask{JourneyID: journey.ID, Title: "orphan journey task"})
	if err == nil {
		t.Fatal("Create with an epic-less journey and no project_id should fail (project underivable)")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("error = %v, want wrapping model.ErrInvalid", err)
	}
	// The error must explain WHY the project could not be derived (the journey
	// has no epic) and name the offending journey, rather than the generic
	// "project_id is required" this whole task exists to eliminate.
	if !strings.Contains(err.Error(), "has no epic") {
		t.Errorf("error = %q, want it to explain the journey has no epic", err.Error())
	}
	if !strings.Contains(err.Error(), journey.ID) {
		t.Errorf("error = %q, want it to name journey %s", err.Error(), journey.ID)
	}
	if !strings.Contains(err.Error(), "project_id") {
		t.Errorf("error = %q, want it to tell the caller to provide project_id", err.Error())
	}
}

// TestCreate_JourneyOnly_JourneyNotFound proves a bogus journey_id surfaces a
// not-found error rather than being treated as project-less/invalid.
func TestCreate_JourneyOnly_JourneyNotFound(t *testing.T) {
	ctx := context.Background()
	svc, _ := newPluginTestTaskService(t)

	_, err := svc.Create(ctx, model.CreateTask{JourneyID: "does-not-exist", Title: "bad journey"})
	if err == nil {
		t.Fatal("Create with a non-existent journey_id should fail")
	}
	if !errors.Is(err, model.ErrNotFound) {
		t.Errorf("error = %v, want wrapping model.ErrNotFound", err)
	}
}

// failGetEpicStore forces the epic lookup during project derivation to fail with
// a caller-supplied error, so the derivation path's error handling is exercised.
type failGetEpicStore struct {
	*pluginsqlite.SQLiteStore
	err error
}

func (s *failGetEpicStore) GetEpic(ctx context.Context, id string) (*model.Epic, error) {
	return nil, s.err
}

// TestCreate_JourneyOnly_EpicLookupError_PreservesErrorClass proves derivation
// does not mask a transport/context failure as a missing epic: the store's real
// error class must survive so retry/classification logic upstream still works.
func TestCreate_JourneyOnly_EpicLookupError_PreservesErrorClass(t *testing.T) {
	ctx := context.Background()
	_, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)

	epic, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: projectID, Name: "Epic"})
	if err != nil {
		t.Fatalf("CreateEpic: %v", err)
	}
	journey, err := store.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "Journey"})
	if err != nil {
		t.Fatalf("CreateJourney: %v", err)
	}

	sentinel := errors.New("boom: transient transport failure")
	svc := NewTaskService(DepsFromFullStore(&failGetEpicStore{SQLiteStore: store, err: sentinel}))

	_, err = svc.Create(ctx, model.CreateTask{JourneyID: journey.ID, Title: "epic lookup fails"})
	if err == nil {
		t.Fatal("expected the epic-derivation error to surface")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want it to preserve the store's real error", err)
	}
	if errors.Is(err, model.ErrNotFound) {
		t.Error("a transport error was masked as model.ErrNotFound")
	}
}
