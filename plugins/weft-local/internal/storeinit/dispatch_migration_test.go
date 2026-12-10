package storeinit

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDispatchReceiptMigrationProductionOpener(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	prior, err := os.ReadFile("../storage/sqlite/testdata/schema_v61.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(prior)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('preserved','historical project','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		store, err := OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		db = store.(*sqlite.SQLiteStore).DB()
		var lineage string
		if err = db.QueryRow(`SELECT value FROM _weft_meta WHERE key='adhoc_store_id'`).Scan(&lineage); err != nil || lineage != "00000000-0000-4000-8000-000000000061" {
			t.Fatalf("migration changed lineage: %v", err)
		}
		var name string
		if err = db.QueryRow(`SELECT name FROM projects WHERE id='preserved'`).Scan(&name); err != nil || name != "historical project" {
			t.Fatalf("lost prior data: %q %v", name, err)
		}
		for _, table := range []string{"dispatch_session_reservations", "dispatch_lifecycle_handles", "dispatch_lifecycle_receipts"} {
			var count int
			if err = db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
				t.Fatalf("migration must add empty %s: count=%d err=%v", table, count, err)
			}
		}
		var triggers int
		if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='dispatch_task_delete_guard'`).Scan(&triggers); err != nil || triggers != 1 {
			t.Fatalf("missing delete guard: %d %v", triggers, err)
		}
		if err = store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
