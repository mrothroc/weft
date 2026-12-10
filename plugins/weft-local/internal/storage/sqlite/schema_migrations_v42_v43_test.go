package sqlite

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// runV42ToV43 executes the authorship migration in its own transaction against
// the test store, mirroring how migrateSchema wraps each step.
func runV42ToV43(t *testing.T, s *SQLiteStore) {
	t.Helper()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := migrateV42ToV43(tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("migrateV42ToV43: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// seedV42Design removes the current-schema author column, then inserts a row in
// the exact column shape the v42 store wrote. This keeps the fixture focused on
// the additive step without duplicating the repository's full historical DDL.
func seedV42Design(t *testing.T, s *SQLiteStore) string {
	t.Helper()
	ctx := context.Background()
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "v42 design project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "v42 design task"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := s.db.Exec(`ALTER TABLE designs DROP COLUMN author`); err != nil {
		t.Fatalf("remove author for v42 fixture: %v", err)
	}

	designID := "design-v42-existing"
	now := formatTime(time.Now())
	if _, err := s.db.Exec(
		`INSERT INTO designs (id, task_id, content, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		designID, task.ID, "historical design", string(model.DesignStatusDraft), now, now,
	); err != nil {
		t.Fatalf("insert v42 design: %v", err)
	}
	return designID
}

func TestMigration_V42ToV43_AddsAuthorAndPreservesExistingRows(t *testing.T) {
	store := newTestStore(t)
	designID := seedV42Design(t, store)

	runV42ToV43(t, store)

	var content, author string
	if err := store.db.QueryRow(
		`SELECT content, author FROM designs WHERE id = ?`, designID,
	).Scan(&content, &author); err != nil {
		t.Fatalf("read migrated design: %v", err)
	}
	if content != "historical design" {
		t.Errorf("content = %q, want historical row preserved", content)
	}
	if author != "" {
		t.Errorf("author = %q, want empty UNDETERMINED value for existing row", author)
	}
}

func TestMigration_V42ToV43_IsIdempotent(t *testing.T) {
	store := newTestStore(t)
	seedV42Design(t, store)

	runV42ToV43(t, store)
	runV42ToV43(t, store)
}
