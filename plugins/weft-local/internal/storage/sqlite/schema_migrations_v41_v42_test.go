package sqlite

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// runV41ToV42 executes the backfill migration in its own transaction against the
// test store, mirroring how migrateSchema wraps each step.
func runV41ToV42(t *testing.T, s *SQLiteStore) {
	t.Helper()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := migrateV41ToV42(tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("migrateV41ToV42: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// TestMigration_V41ToV42_BacklogsJourneylessTasks proves the backfill attaches a
// pre-existing journey-less task (journey_id NULL, as written before the fix) to
// its project's default Backlog journey+epic, and is idempotent on re-run.
func TestMigration_V41ToV42_BacklogsJourneylessTasks(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Legacy project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	// Low-level CreateTask stores journey_id = NULL (no service defaulting),
	// reproducing a task created before default-backlog resolution existed.
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "orphan"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.JourneyID != "" {
		t.Fatalf("precondition failed: task already has journey %q", task.JourneyID)
	}

	runV41ToV42(t, store)

	got, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	wantJourney := storage.DefaultBacklogJourneyID(project.ID)
	wantEpic := storage.DefaultBacklogEpicID(project.ID)
	if got.JourneyID != wantJourney {
		t.Errorf("after backfill journey_id = %q, want %q", got.JourneyID, wantJourney)
	}
	if got.EpicID != wantEpic {
		t.Errorf("after backfill epic_id = %q, want %q", got.EpicID, wantEpic)
	}
	if _, err := store.GetJourney(ctx, wantJourney); err != nil {
		t.Errorf("default journey not created: %v", err)
	}

	// Idempotent: re-running changes nothing and does not duplicate the epic.
	runV41ToV42(t, store)
	again, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask (re-run): %v", err)
	}
	if again.JourneyID != wantJourney || again.EpicID != wantEpic {
		t.Errorf("re-run changed the task: journey=%q epic=%q", again.JourneyID, again.EpicID)
	}
	epics, err := store.ListEpics(ctx, storage.EpicFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatalf("ListEpics: %v", err)
	}
	if len(epics) != 1 {
		t.Fatalf("expected exactly 1 default epic after re-run, got %d", len(epics))
	}
}

// TestMigration_V41ToV42_PreservesExplicitEpic proves the backfill does NOT
// clobber an existing direct epic link: a task can be journey-less yet carry a
// valid explicit epic_id (epic_id is an independent field). The migration sets
// the default journey but leaves the explicit epic intact.
func TestMigration_V41ToV42_PreservesExplicitEpic(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Explicit epic project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	epic, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: project.ID, Name: "Real Epic"})
	if err != nil {
		t.Fatalf("CreateEpic: %v", err)
	}
	// Journey-less task WITH an explicit epic (low-level store, no defaulting).
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, EpicID: epic.ID, Title: "epic but no journey"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.JourneyID != "" || task.EpicID != epic.ID {
		t.Fatalf("precondition failed: journey=%q epic=%q (want journey empty, epic %q)", task.JourneyID, task.EpicID, epic.ID)
	}

	runV41ToV42(t, store)

	got, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.JourneyID != storage.DefaultBacklogJourneyID(project.ID) {
		t.Errorf("journey not backfilled: got %q", got.JourneyID)
	}
	if got.EpicID != epic.ID {
		t.Errorf("explicit epic_id was overwritten: got %q, want preserved %q", got.EpicID, epic.ID)
	}
}

// TestMigration_V41ToV42_PerProjectNoCrossBleed proves each project's
// journey-less tasks attach to that project's OWN default hierarchy.
func TestMigration_V41ToV42_PerProjectNoCrossBleed(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	pa, err := store.CreateProject(ctx, model.CreateProject{Name: "Project A"})
	if err != nil {
		t.Fatalf("CreateProject A: %v", err)
	}
	pb, err := store.CreateProject(ctx, model.CreateProject{Name: "Project B"})
	if err != nil {
		t.Fatalf("CreateProject B: %v", err)
	}
	ta, err := store.CreateTask(ctx, model.CreateTask{ProjectID: pa.ID, Title: "a-orphan"})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	tb, err := store.CreateTask(ctx, model.CreateTask{ProjectID: pb.ID, Title: "b-orphan"})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}

	runV41ToV42(t, store)

	gotA, err := store.GetTask(ctx, ta.ID)
	if err != nil {
		t.Fatalf("GetTask A: %v", err)
	}
	gotB, err := store.GetTask(ctx, tb.ID)
	if err != nil {
		t.Fatalf("GetTask B: %v", err)
	}
	if gotA.JourneyID != storage.DefaultBacklogJourneyID(pa.ID) {
		t.Errorf("task A attached to %q, want project A default %q", gotA.JourneyID, storage.DefaultBacklogJourneyID(pa.ID))
	}
	if gotB.JourneyID != storage.DefaultBacklogJourneyID(pb.ID) {
		t.Errorf("task B attached to %q, want project B default %q", gotB.JourneyID, storage.DefaultBacklogJourneyID(pb.ID))
	}
	if gotA.JourneyID == gotB.JourneyID {
		t.Fatal("cross-project bleed: both tasks share one journey")
	}
}
