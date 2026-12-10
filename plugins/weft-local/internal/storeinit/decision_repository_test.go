package storeinit

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDecisionRepositoryProductionUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v61.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	const original = `{ "required_engine":"engine", "task_spec":{"prompt":"retained"} }`
	if _, err = db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,admission_digest) VALUES('retained-row','retained-task',?,'retained-digest')`, []byte(original)); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := opened.Close(); err != nil {
			t.Error(err)
		}
	}()
	upgraded := opened.(*sqlite.SQLiteStore).DB()
	fresh, err := OpenSQLite(filepath.Join(t.TempDir(), "fresh.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := fresh.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, name := range []string{"task_decisions", "task_decision_revisions", "decision_run_authorizations", "decision_selection_authorizations", "decision_publication_receipts", "decision_settlement_receipts"} {
		old := reviewMigrationRows(t, upgraded, `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('`+name+`') ORDER BY cid`)
		now := reviewMigrationRows(t, fresh.(*sqlite.SQLiteStore).DB(), `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('`+name+`') ORDER BY cid`)
		if len(old) == 0 || !reflect.DeepEqual(old, now) {
			t.Fatal("fresh/upgraded shape differs", name)
		}
		var count int
		if err = upgraded.QueryRow(`SELECT count(*) FROM ` + name).Scan(&count); err != nil || count != 0 {
			t.Fatal("upgrade populated inactive repository", name, err)
		}
	}
	var payload []byte
	var digest string
	if err = upgraded.QueryRow(`SELECT task_spec,admission_digest FROM task_queue WHERE id='retained-row'`).Scan(&payload, &digest); err != nil || string(payload) != original || digest != "retained-digest" {
		t.Fatal("frozen row changed", err)
	}
}
