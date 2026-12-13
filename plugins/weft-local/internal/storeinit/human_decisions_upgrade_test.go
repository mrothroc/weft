package storeinit

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestHumanDecisionsProductionUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "old.db")
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	const stamp = "2026-11-01T00:00:00.100000000Z"
	for _, q := range []string{
		"INSERT INTO projects(id,name,created_at,updated_at) VALUES('p','retained',?1,?1)",
		"INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES('t','p','original',?1,?1)",
		"INSERT INTO decisions(id,project_id,title,created_at,updated_at) VALUES('d','p','retained knowledge',?1,?1)",
		"INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at) VALUES('open','t','root',1,'{}',?1,NULL),('sent','t','root',1,'{}',?1,?1)",
	} {
		if _, err = db.Exec(q, stamp); err != nil {
			t.Fatal(err)
		}
	}
	const query = "SELECT t.id,t.title,d.id,d.title,e.pause_id,e.consumed_at FROM tasks t JOIN decisions d ON d.project_id=t.project_id JOIN pending_escalations e ON e.task_id=t.id ORDER BY e.pause_id"
	before := reviewMigrationRows(t, db, query)
	if len(before) != 2 {
		t.Fatal("missing historical fixture")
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
		if got := reviewMigrationRows(t, db, query); !reflect.DeepEqual(before, got) {
			t.Fatalf("upgrade changed records %v", got)
		}
		var count int
		if err := db.QueryRow("SELECT count(*) FROM human_decision_requests").Scan(&count); err != nil || count != 0 {
			t.Fatalf("unexpected backfill %d: %v", count, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "daemon.db")); !os.IsNotExist(err) {
		t.Fatalf("unexpected daemon database: %v", err)
	}
}
