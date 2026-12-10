package sqlite

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestMigration_V44ToV45_AddsSupersededByAndPreservesExistingDecision(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "migration.db")
	store, err := New(dbPath, dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "v44 migration"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	decision, err := store.CreateDecision(ctx, model.CreateDecision{
		ProjectID: project.ID, Title: "preserve v44 decision", Description: "retained body",
		Rationale: "retained rationale", DecidedBy: model.DecidedByAgent,
	})
	if err != nil {
		t.Fatalf("CreateDecision: %v", err)
	}
	if _, err := store.db.Exec(`ALTER TABLE decisions DROP COLUMN superseded_by`); err != nil {
		t.Fatalf("remove superseded_by for v44 fixture: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, store.db)
	if _, err := store.db.Exec(
		`UPDATE _weft_meta SET value = ? WHERE key = 'schema_version'`, strconv.Itoa(44),
	); err != nil {
		t.Fatalf("stamp v44: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close v44 fixture: %v", err)
	}

	migrated, err := New(dbPath, dir, false)
	if err != nil {
		t.Fatalf("New after v44 stamp: %v", err)
	}
	t.Cleanup(func() { _ = migrated.Close() })

	got, err := migrated.GetDecision(ctx, decision.ID)
	if err != nil {
		t.Fatalf("GetDecision after migration: %v", err)
	}
	if got.Description != "retained body" || got.Rationale != "retained rationale" || got.DecidedBy != model.DecidedByAgent {
		t.Errorf("migrated decision body/authorship changed: %#v", got)
	}
	if got.SupersededBy != "" {
		t.Errorf("migrated superseded_by = %q, want empty (no backfill)", got.SupersededBy)
	}
	var version string
	if err := migrated.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema version = %q, want %d", version, SchemaVersion)
	}
}

func TestMigration_V44ToV45_IsIdempotent(t *testing.T) {
	store := newTestStore(t)
	tx, err := store.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := migrateV44ToV45(tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("migrateV44ToV45: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}
