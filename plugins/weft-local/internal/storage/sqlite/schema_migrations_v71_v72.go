package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const processRecoveryTablesDDL = `
CREATE TABLE worker_process_launches (
 queue_id TEXT NOT NULL,
 lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
 nonce TEXT NOT NULL,
 phase TEXT NOT NULL CHECK(phase IN ('launch_pending','running','finished')),
 binding_json BLOB NOT NULL CHECK(json_valid(binding_json)),
 host_json TEXT NOT NULL CHECK(json_valid(host_json)),
 record_json TEXT NOT NULL CHECK(json_valid(record_json)),
 payload_digest TEXT NOT NULL CHECK(length(payload_digest)=64),
 recorded_at TEXT NOT NULL,
 PRIMARY KEY(queue_id,lease_generation,nonce,phase)
);
CREATE TABLE worker_process_recovery_operations (
 operation_id TEXT PRIMARY KEY NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('begin_census','finish_census')),
 hold_id TEXT NOT NULL REFERENCES worker_process_holds(hold_id),
 principal TEXT NOT NULL,
 intent_digest TEXT NOT NULL CHECK(length(intent_digest)=64),
 generation_fence INTEGER NOT NULL CHECK(typeof(generation_fence)='integer' AND generation_fence>0),
 receipt_json TEXT NOT NULL CHECK(json_valid(receipt_json)),
 recorded_at TEXT NOT NULL
);
CREATE INDEX process_recovery_operations_hold ON worker_process_recovery_operations(hold_id,recorded_at,operation_id);
`

var processRecoveryColumns = []struct{ table, name, definition string }{
	{"task_queue", "process_drain_version", "INTEGER NOT NULL DEFAULT 0 CHECK(process_drain_version IN (0,1))"},
	{"task_queue", "process_host_json", "TEXT CHECK((process_drain_version=0 AND process_host_json IS NULL) OR (process_drain_version=1 AND process_host_json IS NOT NULL AND json_valid(process_host_json)))"},
	{"worker_process_holds", "recovery_record_json", "TEXT CHECK(recovery_record_json IS NULL OR json_valid(recovery_record_json))"},
	{"worker_process_holds", "recovery_digest", "TEXT CHECK((recovery_record_json IS NULL AND recovery_digest IS NULL) OR (recovery_record_json IS NOT NULL AND recovery_digest IS NOT NULL AND length(recovery_digest)=64))"},
	{"worker_process_holds", "pending_census_id", "TEXT"},
	{"worker_process_holds", "pending_census_principal", "TEXT CHECK((pending_census_id IS NULL AND pending_census_principal IS NULL) OR (pending_census_id IS NOT NULL AND pending_census_principal IS NOT NULL AND length(pending_census_principal)>0))"},
	{"worker_process_holds", "recovered_at", "TEXT"},
}

func init() {
	migrationSteps = append(migrationSteps, declareMigration(71, 72, migrateV71ToV72, preservesTables))
}

func migrateV71ToV72(tx *sql.Tx) error {
	if known, err := ensureProcessHoldSuccessorReplay(tx); err != nil {
		return fmt.Errorf("unknown process recovery successor shape: %w", err)
	} else if known {
		return nil
	}
	for _, c := range processRecoveryColumns {
		exists, err := tableColumnExists(tx, c.table, c.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err = tx.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.name + " " + c.definition); err != nil {
				return err
			}
		}
	}
	if err := ensureDispatchSchema(tx, processRecoveryTablesDDL, ""); err != nil {
		return err
	}
	return installDecisionMigrationFences(tx)
}

func currentProcessHoldSchemaDDL() string {
	var additions []string
	for _, c := range processRecoveryColumns {
		if c.table == "worker_process_holds" {
			additions = append(additions, c.name+" "+c.definition)
		}
	}
	return strings.Replace(processHoldSchemaDDL, ",\n UNIQUE(provider", ", "+strings.Join(additions, ", ")+",\n UNIQUE(provider", 1)
}

func (s *SQLiteStore) verifyProcessRecoverySchema() error {
	tx, err := beginStoreTx(context.Background(), s.db, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = verifyDispatchSchema(tx.Tx, processRecoveryTablesDDL, ""); err != nil {
		return err
	}
	var queueDDL string
	if err = tx.QueryRow("SELECT sql FROM sqlite_master WHERE name='task_queue'").Scan(&queueDDL); err != nil {
		return err
	}
	for _, c := range processRecoveryColumns {
		if c.table == "task_queue" && !strings.Contains(normalizedDispatchDDL(queueDDL), normalizedDispatchDDL(c.name+" "+c.definition)) {
			return fmt.Errorf("incompatible process recovery column: %s", c.name)
		}
	}
	for _, c := range processRecoveryColumns {
		exists, err := tableColumnExists(tx.Tx, c.table, c.name)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("missing process recovery column: %s.%s", c.table, c.name)
		}
	}
	return nil
}

func ensureProcessHoldSuccessorReplay(tx *sql.Tx) (bool, error) {
	var count int
	if err := tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('worker_process_launches','worker_process_recovery_operations')").Scan(&count); err != nil {
		return false, err
	}
	known := count != 0
	for _, c := range processRecoveryColumns {
		exists, err := tableColumnExists(tx, c.table, c.name)
		if err != nil {
			return false, err
		}
		known = known || exists
	}
	if !known {
		return false, nil
	}
	if err := verifyProcessHoldSuccessorSchema(tx); err != nil {
		return false, err
	}
	return true, nil
}

func processRecoveryQueueSchema() (string, error) {
	var tables strings.Builder
	for _, statement := range strings.Split(schema, ";") {
		statement = strings.TrimSpace(statement)
		if strings.HasPrefix(statement, "CREATE TABLE IF NOT EXISTS task_queue (") {
			at := strings.LastIndex(statement, "\n)")
			if at < 0 {
				return "", fmt.Errorf("current queue schema declaration unavailable")
			}
			var additions []string
			for _, c := range processRecoveryColumns {
				if c.table == "task_queue" {
					additions = append(additions, c.name+" "+c.definition)
				}
			}
			statement = statement[:len(statement)-1] + ", " + strings.Join(additions, ", ") + ")"
			tables.WriteString(strings.Replace(statement, "CREATE TABLE IF NOT EXISTS", "CREATE TABLE", 1) + ";\n")
		} else if strings.HasPrefix(statement, "CREATE INDEX IF NOT EXISTS idx_task_queue_") || strings.HasPrefix(statement, "CREATE UNIQUE INDEX IF NOT EXISTS idx_task_queue_") {
			tables.WriteString(strings.Replace(statement, " IF NOT EXISTS", "", 1) + ";\n")
		}
	}
	if tables.Len() == 0 {
		return "", fmt.Errorf("current queue schema declaration unavailable")
	}
	return tables.String(), nil
}

func verifyProcessHoldSuccessorSchema(tx *sql.Tx) error {
	queue, err := processRecoveryQueueSchema()
	if err != nil {
		return err
	}
	hasExternalEffectState, err := tableColumnExists(tx, "task_queue", "external_effect_recovery_state")
	if err != nil {
		return err
	}
	if hasExternalEffectState {
		if err := verifyPreEntryDecisionsTable(tx); err != nil {
			return err
		}
		table, indexes, _ := strings.Cut(queue, ";\n")
		queue = strings.TrimSuffix(table, ")") + ", " + strings.Join(externalEffectRecoveryColumns(), ", ") + ");\n" + indexes
	}
	ddl := currentProcessHoldSchemaDDL() + processRecoveryTablesDDL + queue
	if err = verifyDispatchSchema(tx, currentProcessHoldSchemaDDL()+processRecoveryTablesDDL, ""); err != nil {
		return err
	}
	if err = verifyDispatchSchema(tx, queue, ""); err != nil {
		// Released upgrades can leave the original trailing newline before the
		// admission or drain-hold columns. Verify the exact serializations.
		upgraded := strings.Replace(queue, "CHECK(process_drain_hold_required IN (0,1))\n, process_drain_version", "CHECK(process_drain_hold_required IN (0,1)), process_drain_version", 1)
		historical := strings.Replace(upgraded, "lease_generation >= 0),", "lease_generation >= 0)\n,", 1)
		if err = verifyDispatchSchema(tx, historical, ""); err != nil {
			fromV69 := strings.Replace(upgraded, "grant_run_contract_version IN (1,2)),\n    process_drain_hold_required", "grant_run_contract_version IN (1,2))\n, process_drain_hold_required", 1)
			if err = verifyDispatchSchema(tx, fromV69, ""); err != nil {
				return err
			}
		}
	}
	expected := 0
	for _, statement := range strings.Split(ddl, ";") {
		if strings.TrimSpace(statement) != "" {
			expected++
		}
	}
	for _, table := range []string{"worker_process_holds", "worker_process_launches", "worker_process_recovery_operations", "task_queue"} {
		for _, fence := range decisionMigrationFences(table) {
			if err = verifyDispatchSchema(tx, "", fence.definition); err != nil {
				return err
			}
			expected++
		}
	}
	var actual int
	if err = tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE tbl_name IN ('worker_process_holds','worker_process_launches','worker_process_recovery_operations','task_queue') AND sql IS NOT NULL").Scan(&actual); err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("unknown process recovery successor schema objects")
	}
	return verifyProcessDrainGrantPolicy(tx)
}
