package sqlite

import (
	"context"
	"testing"
)

func runV43ToV44(t *testing.T, s *SQLiteStore) {
	t.Helper()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := migrateV43ToV44(tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("migrateV43ToV44: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

func TestMigration_V43ToV44_DropsRetiredWorkSessionChildren(t *testing.T) {
	store := newTestStore(t)
	for _, stmt := range []string{
		`CREATE TABLE work_session_primer_refs (id TEXT PRIMARY KEY)`,
		`CREATE TABLE work_session_waivers (id TEXT PRIMARY KEY)`,
	} {
		if _, err := store.db.Exec(stmt); err != nil {
			t.Fatalf("seed retired table: %v", err)
		}
	}

	runV43ToV44(t, store)

	for _, table := range []string{"work_session_primer_refs", "work_session_waivers"} {
		var count int
		if err := store.db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
		).Scan(&count); err != nil {
			t.Fatalf("inspect %s: %v", table, err)
		}
		if count != 0 {
			t.Errorf("retired table %s still exists", table)
		}
	}
}

func TestMigration_V43ToV44_IsIdempotent(t *testing.T) {
	store := newTestStore(t)
	runV43ToV44(t, store)
	runV43ToV44(t, store)
}
