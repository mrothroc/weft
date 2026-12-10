package sqlite

import (
	"database/sql"
	"strings"
)

// Source cancellation is an acquisition-bound effect in the existing ledger,
// not a synthetic run or task-ID tombstone.
var schedulerCancelExecutionDDL = strings.Replace(schedulerDispatchExecutionDDL, "'gate_evaluation','session_begin')", "'gate_evaluation','session_begin','scheduler_cancel')", 1)
var schedulerCancelTablesDDL = schedulerReservationDDL + schedulerCancelExecutionDDL
var schedulerCancelSchemaDDL = schedulerCancelTablesDDL + dispatchExecutionDeleteTriggerDDL

func schedulerDispatchTablesFor(tx *sql.Tx) string {
	var actual string
	if tx.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name='dispatch_lifecycle_receipts'").Scan(&actual) == nil {
		_, receipt, _ := strings.Cut(schedulerCancelExecutionDDL, "CREATE TABLE dispatch_lifecycle_receipts")
		receipt, _, _ = strings.Cut(receipt, ";")
		if normalizedDispatchDDL(actual) == normalizedDispatchDDL("CREATE TABLE dispatch_lifecycle_receipts"+receipt) {
			return schedulerCancelTablesDDL
		}
	}
	return schedulerDispatchTablesDDL
}

const schedulerCancelReceiptCopySQL = `INSERT INTO dispatch_lifecycle_receipts(authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at)
 SELECT authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at FROM dispatch_receipts_before_cancel`

func migrateV68ToV69(tx *sql.Tx) error {
	tables := schedulerDispatchTablesFor(tx)
	if err := verifySchedulerDispatchEvidence(tx); err != nil {
		return err
	}
	if tables == schedulerCancelTablesDDL {
		return nil
	}
	_, receipt, _ := strings.Cut(schedulerCancelExecutionDDL, "CREATE TABLE dispatch_lifecycle_receipts")
	receipt, _, _ = strings.Cut(receipt, ";")
	for _, statement := range []string{
		"DROP TRIGGER dispatch_task_delete_guard",
		"ALTER TABLE dispatch_lifecycle_receipts RENAME TO dispatch_receipts_before_cancel",
		"CREATE TABLE dispatch_lifecycle_receipts" + receipt,
		schedulerCancelReceiptCopySQL,
		"DROP TABLE dispatch_receipts_before_cancel",
	} {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return ensureDispatchSchema(tx, schedulerCancelTablesDDL, dispatchExecutionDeleteTriggerDDL)
}
