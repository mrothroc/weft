package storeinit

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDecisionClaimProductionUpgrade(t *testing.T) {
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
	const original = `{ "required_engine":"engine", "task_spec":{"prompt":"frozen"} }`
	if _, err = db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,admission_digest) VALUES('retained-row','retained-task',?,'retained-digest')`, []byte(original)); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := upgraded.Close(); err != nil {
			t.Error(err)
		}
	}()
	fresh, err := OpenSQLite(filepath.Join(t.TempDir(), "fresh.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := fresh.Close(); err != nil {
			t.Error(err)
		}
	}()
	oldDB, newDB := upgraded.(*sqlite.SQLiteStore).DB(), fresh.(*sqlite.SQLiteStore).DB()
	old := reviewMigrationRows(t, oldDB, `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('decision_consumption_claims') ORDER BY cid`)
	now := reviewMigrationRows(t, newDB, `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('decision_consumption_claims') ORDER BY cid`)
	if len(old) == 0 || !reflect.DeepEqual(old, now) {
		t.Fatal("fresh/upgraded claim columns disagree")
	}
	a := reviewMigrationRows(t, oldDB, `SELECT name,sql FROM sqlite_master WHERE type='trigger' AND name LIKE 'decision_claim_%' ORDER BY name`)
	b := reviewMigrationRows(t, newDB, `SELECT name,sql FROM sqlite_master WHERE type='trigger' AND name LIKE 'decision_claim_%' ORDER BY name`)
	if len(a) != 6 || !reflect.DeepEqual(a, b) {
		t.Fatal("fresh/upgraded claim guards disagree")
	}
	var claims int
	if err = oldDB.QueryRow(`SELECT count(*) FROM decision_consumption_claims`).Scan(&claims); err != nil || claims != 0 {
		t.Fatal("upgrade activated claims", err)
	}
	var payload []byte
	var digest string
	if err = oldDB.QueryRow(`SELECT task_spec,admission_digest FROM task_queue WHERE id='retained-row'`).Scan(&payload, &digest); err != nil || string(payload) != original || digest != "retained-digest" {
		t.Fatal("frozen admission changed", err)
	}
}
