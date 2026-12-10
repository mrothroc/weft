package storeinit

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestOpenSQLiteAdhocTaskMigration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v59.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,lease_generation,run_attempt) VALUES('retained-pool','fixture-task','{"required_engine":"engine"}','pending',7,3)`); err != nil {
		t.Fatal(err)
	}
	before := reviewMigrationRows(t, raw, `SELECT id,task_id,task_spec,status,lease_generation,run_attempt FROM task_queue`)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	db := store.(*sqlite.SQLiteStore).DB()
	tables := reviewMigrationRows(t, db, `SELECT name FROM sqlite_master WHERE type='table' AND name IN ('adhoc_task_guards','adhoc_task_receipts') ORDER BY name`)
	if len(tables) != 2 {
		t.Fatalf("missing SDLC coordination tables: got %d want 2", len(tables))
	}
	var version string
	if err := db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != strconv.Itoa(sqlite.SchemaVersion) {
		t.Fatalf("assigned version=%q constant=%d error=%v", version, sqlite.SchemaVersion, err)
	}
	after := reviewMigrationRows(t, db, `SELECT id,task_id,task_spec,status,lease_generation,run_attempt FROM task_queue`)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("upgrade changed pool authority rows")
	}
	fresh, err := OpenSQLite(filepath.Join(root, "fresh.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := fresh.Close(); err != nil {
			t.Error(err)
		}
	}()
	freshDB := fresh.(*sqlite.SQLiteStore).DB()
	for _, table := range []string{"adhoc_task_guards", "adhoc_task_receipts", "task_queue"} {
		query := `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('` + table + `') ORDER BY cid`
		if !reflect.DeepEqual(reviewMigrationRows(t, db, query), reviewMigrationRows(t, freshDB, query)) {
			t.Fatalf("fresh/upgraded %s columns disagree", table)
		}
	}
	query := `SELECT name,sql FROM sqlite_master WHERE type='index' AND tbl_name IN ('adhoc_task_guards','adhoc_task_receipts') ORDER BY name`
	if !reflect.DeepEqual(reviewMigrationRows(t, db, query), reviewMigrationRows(t, freshDB, query)) {
		t.Fatal("fresh/upgraded coordination indexes disagree")
	}
}

func TestOpenSQLiteAdhocMigrationRejectsForeignGuardShape(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "foreign.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v59.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE adhoc_task_guards(task_id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSQLite(path, root, false)
	if err == nil {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("foreign task guard shape accepted")
	}
	check, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := check.Close(); err != nil {
			t.Error(err)
		}
	}()
	var version string
	if err := check.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != "59" {
		t.Fatalf("failed upgrade stamped version: %s %v", version, err)
	}
}
