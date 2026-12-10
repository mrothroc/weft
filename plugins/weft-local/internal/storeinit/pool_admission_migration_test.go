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

func TestOpenSQLitePoolAdmissionMigration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v58.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	columns := reviewMigrationRows(t, raw, `SELECT name FROM pragma_table_info('task_queue') ORDER BY cid`)
	for _, status := range []string{"pending", "leased", "completed", "failed"} {
		if _, err := raw.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,priority,leased_at,leased_by,lease_expires_at,project_root,terminal_at,lease_generation) VALUES(?,?,'{"required_engine":"engine"}',?,7,'2026-01-01 00:00:00','old-holder','2099-01-01 00:00:00','/retained','2026-01-02 00:00:00',42)`, status, "subject-"+status, status); err != nil {
			t.Fatal(err)
		}
	}
	before := reviewMigrationRows(t, raw, `SELECT id,task_id,task_spec,status,priority,leased_at,leased_by,lease_expires_at,project_root,created_at,terminal_at,lease_generation FROM task_queue ORDER BY id`)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	after := reviewMigrationRows(t, store.(*sqlite.SQLiteStore).DB(), `SELECT id,task_id,task_spec,status,priority,leased_at,leased_by,lease_expires_at,project_root,created_at,terminal_at,lease_generation FROM task_queue ORDER BY id`)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("upgrade changed retained row bytes")
	}
	for _, row := range reviewMigrationRows(t, store.(*sqlite.SQLiteStore).DB(), `SELECT admission_key,admission_digest,run_id,dispatched_at,placement,predecessor_run_id,run_attempt,grant_run_contract_version FROM task_queue`) {
		for _, value := range row {
			if value != nil {
				t.Fatalf("legacy identity backfilled: %v", row)
			}
		}
	}
	var version string
	if err := store.(*sqlite.SQLiteStore).DB().QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != strconv.Itoa(sqlite.SchemaVersion) {
		t.Fatalf("assigned version=%q constant=%d err=%v", version, sqlite.SchemaVersion, err)
	}
	fresh, err := OpenSQLite(filepath.Join(t.TempDir(), "fresh.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fresh.Close(); err != nil {
			t.Error(err)
		}
	})
	upgraded := reviewMigrationRows(t, store.(*sqlite.SQLiteStore).DB(), `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('task_queue') ORDER BY cid`)
	freshColumns := reviewMigrationRows(t, fresh.(*sqlite.SQLiteStore).DB(), `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('task_queue') ORDER BY cid`)
	addedColumns := []string{"admission_key", "admission_digest", "run_id", "dispatched_at", "placement", "predecessor_run_id", "run_attempt", "grant_run_contract_version", "process_drain_hold_required", "process_drain_version", "process_host_json", "external_effect_recovery_state", "grant_acknowledgement_state"}
	addedColumns = append(addedColumns, "external_effect_recovery_grant", "external_effect_recovery_reason", "external_effect_recovery_workspace_kind", "external_effect_recovery_runtime_locator")
	if !reflect.DeepEqual(upgraded, freshColumns) || len(upgraded) != len(columns)+len(addedColumns) {
		t.Fatal("fresh/upgraded queue columns disagree")
	}
	for i, name := range addedColumns {
		if upgraded[len(columns)+i][1] != name {
			t.Fatalf("migration addition order: got %v want %s", upgraded[len(columns)+i][1], name)
		}
	}
	for _, db := range []*sql.DB{store.(*sqlite.SQLiteStore).DB(), fresh.(*sqlite.SQLiteStore).DB()} {
		proofColumns := reviewMigrationRows(t, db, `SELECT name,pk FROM pragma_table_info('external_effect_pre_entry_decisions') ORDER BY cid`)
		wantProof := [][]any{{"run_id", int64(1)}, {"lease_token", int64(2)}, {"lease_generation", int64(3)},
			{"project_root", int64(0)}, {"worktree_path", int64(0)}, {"grant_json", int64(0)}}
		if !reflect.DeepEqual(proofColumns, wantProof) || len(reviewMigrationRows(t, db, `SELECT id FROM pragma_foreign_key_list('external_effect_pre_entry_decisions')`)) != 0 {
			t.Fatalf("pre-entry decision inventory = %v, want an exact-grant key without foreign keys", proofColumns)
		}
		indexes := reviewMigrationRows(t, db, `SELECT name,"unique",partial FROM pragma_index_list('task_queue') WHERE name IN ('idx_task_queue_admission_key','idx_task_queue_run_id') ORDER BY name`)
		if len(indexes) != 2 {
			t.Fatalf("partial admission indexes missing: %v", indexes)
		}
		for _, row := range indexes {
			if row[1] != int64(1) || row[2] != int64(1) {
				t.Fatalf("index not partial unique: %v", row)
			}
		}
		expiryIndex := reviewMigrationRows(t, db, `SELECT name FROM pragma_index_info('idx_task_queue_lease_expiry') ORDER BY seqno`)
		if !reflect.DeepEqual(expiryIndex, [][]any{{"status"}, {"lease_expires_at"}}) {
			t.Fatalf("lease expiry index inventory = %v", expiryIndex)
		}
		proofIndexes := reviewMigrationRows(t, db, `SELECT name FROM pragma_index_info('idx_effect_pre_entry_root')`)
		if !reflect.DeepEqual(proofIndexes, [][]any{{"project_root"}}) {
			t.Fatalf("pre-entry root index inventory = %v", proofIndexes)
		}
		if _, err := db.Exec(`INSERT INTO task_queue(id,task_id,task_spec) VALUES('counter-probe','subject','{}')`); err != nil {
			t.Fatal(err)
		}
		for _, invalid := range []any{-1, 1.5, "not-integer", "9223372036854775808"} {
			if _, err := db.Exec(`UPDATE task_queue SET run_attempt=? WHERE id='counter-probe'`, invalid); err == nil {
				t.Fatalf("invalid counter accepted: %v", invalid)
			}
		}
	}
}
