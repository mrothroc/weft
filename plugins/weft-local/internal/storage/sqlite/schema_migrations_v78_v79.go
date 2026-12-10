package sqlite

import (
	"database/sql"
	"fmt"
)

const poolCoordinationSchemaVersion = 79

const poolAdoptionsDDL = `CREATE TABLE dispatch_pool_adoptions (
	row_key TEXT PRIMARY KEY CHECK(row_key<>''),
	task_id TEXT NOT NULL CHECK(task_id<>''),
	run_id TEXT NOT NULL UNIQUE CHECK(run_id<>''),
	acceptance_effect_id TEXT NOT NULL UNIQUE,
	phase TEXT NOT NULL CHECK(phase IN ('adopted','closed')),
	lock_operation_id TEXT UNIQUE REFERENCES dispatch_pool_receipts(operation_id) DEFERRABLE INITIALLY DEFERRED
		CHECK(lock_operation_id IS NULL OR (lock_operation_id<>'' AND phase='adopted'))
) STRICT`
const poolAdoptedTaskDDL = `CREATE UNIQUE INDEX dispatch_pool_adopted_task ON dispatch_pool_adoptions(task_id) WHERE phase='adopted'`
const poolReceiptsDDL = `CREATE TABLE dispatch_pool_receipts (
	operation_id TEXT PRIMARY KEY CHECK(operation_id<>''),
	row_key TEXT NOT NULL CHECK(row_key<>''),
	generation INTEGER NOT NULL CHECK(generation>=0),
	slot TEXT NOT NULL,
	kind TEXT NOT NULL CHECK(kind IN ('adopt','lock','ack','progress','complete','fail','escalate','release')),
	request_digest TEXT NOT NULL CHECK(length(request_digest)=64 AND request_digest NOT GLOB '*[^0-9a-f]*'),
	disposition TEXT NOT NULL CHECK(disposition IN ('applied','refused','cancelled')),
	receipt TEXT NOT NULL CHECK(json_valid(receipt) AND json_type(receipt)='object'),
	undo TEXT CHECK(undo IS NULL OR (kind='lock' AND disposition='applied' AND json_valid(undo))),
	UNIQUE(row_key,generation,slot),
	CHECK((generation=0)=(kind='adopt')),
	CHECK((kind IN ('complete','fail','escalate') AND slot='terminal')
		OR (kind='progress' AND slot GLOB 'progress/?*')
		OR (kind IN ('adopt','lock','ack','release') AND slot=kind))
) STRICT`
const poolTaskDeleteDDL = `CREATE TRIGGER dispatch_pool_task_delete_guard BEFORE DELETE ON tasks
WHEN EXISTS(SELECT 1 FROM dispatch_pool_adoptions WHERE task_id=OLD.id AND phase='adopted')
BEGIN SELECT RAISE(ABORT,'dispatch_lifecycle_busy'); END`

const poolCoordinationDDL = poolAdoptionsDDL + ";\n" + poolAdoptedTaskDDL + ";\n" +
	poolReceiptsDDL + ";\n" + poolTaskDeleteDDL + ";\n"

func init() {
	migrationSteps = append(migrationSteps, declareMigration(poolCoordinationSchemaVersion-1, poolCoordinationSchemaVersion, migratePoolCoordination, preservesTables))
}

func migratePoolCoordination(tx *sql.Tx) error {
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name IN (
		'dispatch_pool_adoptions','dispatch_pool_receipts','dispatch_pool_adopted_task','dispatch_pool_task_delete_guard')`).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		// Rebuilding tasks during a historical upgrade drops its trigger.
		if err := ensureDispatchSchema(tx, "", poolTaskDeleteDDL); err != nil {
			return err
		}
		return verifyPoolCoordinationSchema(tx)
	}
	_, err := tx.Exec(poolCoordinationDDL)
	return err
}

func verifyPoolCoordinationSchema(db interface{ QueryRow(string, ...any) *sql.Row }) error {
	for name, expected := range map[string]string{
		"dispatch_pool_adoptions": poolAdoptionsDDL, "dispatch_pool_receipts": poolReceiptsDDL,
		"dispatch_pool_adopted_task": poolAdoptedTaskDDL, "dispatch_pool_task_delete_guard": poolTaskDeleteDDL,
	} {
		var ddl string
		if err := db.QueryRow("SELECT sql FROM sqlite_schema WHERE name=?", name).Scan(&ddl); err != nil {
			return fmt.Errorf("read %s schema: %w", name, err)
		}
		if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(expected) {
			return fmt.Errorf("incompatible %s schema", name)
		}
	}
	return nil
}
