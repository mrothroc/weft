package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func replayCatalog(t *testing.T, db *sql.DB) [][]any {
	t.Helper()
	rows, err := db.Query("SELECT type,name,tbl_name,sql FROM sqlite_master ORDER BY type,name")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out [][]any
	for rows.Next() {
		var kind, name, table string
		var ddl sql.NullString
		if err = rows.Scan(&kind, &name, &table, &ddl); err != nil {
			t.Fatal(err)
		}
		out = append(out, []any{kind, name, table, ddl})
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
func applyHoldReplay(t *testing.T, db *sql.DB) error {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = migrateV69ToV70(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func TestProcessHoldReplayGenuineV69KeepsReleasedShape(t *testing.T) {
	_, db := processDrainV69DB(t)
	if err := applyHoldReplay(t, db); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = verifyDispatchSchema(tx, processHoldSchemaDDL, ""); err != nil {
		t.Fatal("genuine v69 changed released v70 shape", err)
	}
	for _, table := range []string{"worker_process_launches", "worker_process_recovery_operations"} {
		var n int
		if err = tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE name=?", table).Scan(&n); err != nil || n != 0 {
			t.Fatal("released step installed successor", table, err)
		}
	}
	exists, err := tableColumnExists(tx, "task_queue", "process_drain_version")
	if err != nil || exists {
		t.Fatal("released step issued recovery authority", err)
	}
}
func TestProcessHoldReplayCompleteSuccessorPreservesEvidence(t *testing.T) {
	s, h, record := recoveryTestFixture(t)
	begin := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
	if _, err := recoveryTestApply(t, s, begin); err != nil {
		t.Fatal(err)
	}
	catalog := replayCatalog(t, s.DB())
	data := map[string][][]any{}
	cols := map[string][]string{}
	for _, table := range []string{"task_queue", "worker_process_holds", "worker_process_launches", "worker_process_recovery_operations"} {
		cols[table] = processDrainColumns(t, s.DB(), table)
		data[table] = processDrainSnapshot(t, s.DB(), table, cols[table])
	}
	if err := applyHoldReplay(t, s.DB()); err != nil {
		t.Fatal("complete known successor refused", err)
	}
	if !reflect.DeepEqual(catalog, replayCatalog(t, s.DB())) {
		t.Fatal("successor replay installed or changed an object")
	}
	for table, columns := range cols {
		if !reflect.DeepEqual(data[table], processDrainSnapshot(t, s.DB(), table, columns)) {
			t.Fatal("successor replay changed retained evidence", table)
		}
	}
}
func TestProcessHoldReplayRefusesUnknownSuccessor(t *testing.T) {
	changes := map[string]string{
		"hold_column":        "ALTER TABLE worker_process_holds ADD COLUMN unknown_successor TEXT",
		"launch_column":      "ALTER TABLE worker_process_launches ADD COLUMN unknown_successor TEXT",
		"receipt_column":     "ALTER TABLE worker_process_recovery_operations ADD COLUMN unknown_successor TEXT",
		"queue_column":       "ALTER TABLE task_queue ADD COLUMN unknown_successor TEXT",
		"partial_hold":       "ALTER TABLE worker_process_holds DROP COLUMN recovered_at",
		"missing_launches":   "DROP TABLE worker_process_launches",
		"missing_receipts":   "DROP TABLE worker_process_recovery_operations",
		"wrong_index":        "DROP INDEX process_recovery_operations_hold; CREATE INDEX process_recovery_operations_hold ON worker_process_recovery_operations(operation_id)",
		"unknown_index":      "CREATE INDEX unknown_successor ON worker_process_holds(hold_id)",
		"hold_constraint":    `PRAGMA writable_schema=ON; UPDATE sqlite_master SET sql=replace(sql,"hold_revision>0","hold_revision>=0") WHERE name='worker_process_holds'; PRAGMA writable_schema=OFF`,
		"launch_constraint":  `PRAGMA writable_schema=ON; UPDATE sqlite_master SET sql=replace(sql,"lease_generation>0","lease_generation>=0") WHERE name='worker_process_launches'; PRAGMA writable_schema=OFF`,
		"receipt_constraint": `PRAGMA writable_schema=ON; UPDATE sqlite_master SET sql=replace(sql,"generation_fence>0","generation_fence>=0") WHERE name='worker_process_recovery_operations'; PRAGMA writable_schema=OFF`,
		"queue_constraint":   `PRAGMA writable_schema=ON; UPDATE sqlite_master SET sql=replace(sql,"process_drain_version IN (0,1)","process_drain_version IN (0,1,2)") WHERE name='task_queue'; PRAGMA writable_schema=OFF`,
	}
	for _, name := range []string{"process_holds_capacity", "process_holds_material", "process_holds_task", "process_recovery_operations_hold", "idx_task_queue_lease_expiry"} {
		changes[name] = "DROP INDEX " + name
	}
	for _, table := range []string{"worker_process_holds", "worker_process_launches", "worker_process_recovery_operations", "task_queue"} {
		f := decisionMigrationFences(table)[0]
		changes["fence_"+table] = "DROP TRIGGER " + f.name
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			if _, err := s.DB().Exec(change); err != nil {
				t.Fatal(err)
			}
			before := replayCatalog(t, s.DB())
			err := applyHoldReplay(t, s.DB())
			if err == nil {
				t.Fatal("accepted mutated successor", name)
			}
			if !strings.Contains(err.Error(), "schema") && !strings.Contains(err.Error(), "successor") {
				t.Fatal("unexpected refusal", err)
			}
			if !reflect.DeepEqual(before, replayCatalog(t, s.DB())) {
				t.Fatal("refusal repaired unknown successor", name)
			}
		})
	}
}

func TestProcessHoldReplayHistoricalSuccessorPreservesEvidence(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/schema_v57.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	before := replayCatalog(t, s.DB())
	if err = applyHoldReplay(t, s.DB()); err != nil {
		t.Fatal("historical successor refused", err)
	}
	if !reflect.DeepEqual(before, replayCatalog(t, s.DB())) {
		t.Fatal("historical successor changed during replay")
	}
}
