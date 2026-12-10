package storeinit

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestProviderAdmissionKeyProductionUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	raw, err := os.ReadFile("../storage/sqlite/testdata/schema_v61.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	const payload = `{ "required_engine":"engine", "task_spec":{"prompt":"retained"} }`
	if _, err = db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,lease_expires_at,admission_key,admission_digest,run_id,dispatched_at,placement,run_attempt) VALUES('retained-row','retained-task',?,'leased','owner',1,?,'retained-key','retained-digest','retained-run','2026-10-29T00:00:00.000000000Z','pool',1)`, []byte(payload), time.Now().UTC().Add(time.Hour).Format(time.RFC3339)); err != nil {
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
	s := opened.(*sqlite.SQLiteStore)
	var actual []byte
	var digest string
	var version sql.NullInt64
	if err = s.DB().QueryRow(`SELECT task_spec,admission_digest,grant_run_contract_version FROM task_queue WHERE id='retained-row'`).Scan(&actual, &digest, &version); err != nil {
		t.Fatal(err)
	}
	if string(actual) != payload || digest != "retained-digest" || version.Valid {
		t.Fatal("production opener modified retained acquisition")
	}
}
