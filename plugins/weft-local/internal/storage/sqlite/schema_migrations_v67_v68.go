package sqlite

import (
	"database/sql"
	"errors"
	"strings"
)

// The existing reservation owner now represents either a work session or an
// immutable scheduler grant/negative seal. Negative seals have no fake task.
const schedulerReservationDDL = `CREATE TABLE dispatch_session_reservations (
 preparation_id TEXT PRIMARY KEY, request_digest TEXT NOT NULL,
 request BLOB NOT NULL, provider_namespace TEXT NOT NULL,
 task_id TEXT, repo_root TEXT NOT NULL, session_id TEXT UNIQUE,
 ownership_token TEXT UNIQUE,
 reservation_kind TEXT NOT NULL DEFAULT 'work_session' CHECK(reservation_kind IN ('work_session','scheduler_lease')),
 state TEXT NOT NULL, run_id TEXT, abandon_effect_id TEXT UNIQUE,
 scheduler_receipt BLOB,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 CHECK((reservation_kind='work_session' AND task_id IS NOT NULL AND session_id IS NOT NULL AND ownership_token IS NOT NULL AND scheduler_receipt IS NULL AND state IN ('reserved','bound','transferred','released','abandoned') AND
 ((state IN ('bound','transferred','abandoned')) = (run_id IS NOT NULL)) AND ((state='abandoned') = (abandon_effect_id IS NOT NULL))) OR
 (reservation_kind='scheduler_lease' AND session_id IS NULL AND ownership_token IS NULL AND run_id IS NULL AND abandon_effect_id IS NULL AND scheduler_receipt IS NOT NULL AND
 ((state='sealed_no_grant' AND task_id IS NULL) OR (state='granted' AND task_id IS NOT NULL))))
);
CREATE UNIQUE INDEX dispatch_reservation_slot ON dispatch_session_reservations(task_id,repo_root)
 WHERE reservation_kind='work_session' AND state IN ('reserved','bound');
`

var schedulerDispatchExecutionDDL = strings.Replace(strings.Replace(strings.Replace(dispatchExecutionTablesDDL,
	" claimant TEXT, claimed_at TEXT,", " claimant TEXT, claimed_at TEXT, occurrence_id TEXT, occurrence_policy BLOB, scheduler_origin BLOB, scheduler_settled INTEGER NOT NULL DEFAULT 0 CHECK(scheduler_settled IN (0,1)),", 1),
	"'seal_rejected','acceptance'))", "'seal_rejected','acceptance','scheduler_transfer','scheduler_feedback','scheduler_cancel'))", 1), "CREATE TABLE dispatch_lifecycle_receipts", schedulerHandleIndexesDDL+"CREATE TABLE dispatch_lifecycle_receipts", 1) + schedulerReceiptIndexesDDL

const schedulerHandleIndexesDDL = `CREATE INDEX dispatch_scheduler_due ON dispatch_lifecycle_handles(provider_namespace,json_extract(binding,'$.repo_root'),run_id)
 WHERE authority_kind='submission' AND scheduler_origin IS NOT NULL AND scheduler_settled=0 AND phase<>'rejected';
CREATE INDEX dispatch_submission_run ON dispatch_lifecycle_handles(run_id) WHERE authority_kind='submission';
CREATE INDEX dispatch_submission_task ON dispatch_lifecycle_handles(task_id,run_id) WHERE authority_kind='submission';
CREATE INDEX dispatch_scheduler_expiry ON dispatch_lifecycle_handles(expires_at,task_id) WHERE authority_kind='task_execution' AND holder_kind='scheduler';
`
const schedulerReceiptIndexesDDL = `CREATE INDEX dispatch_receipt_run ON dispatch_lifecycle_receipts(run_id,effect_kind) WHERE authority_kind='submission';
CREATE INDEX dispatch_scheduler_source ON dispatch_lifecycle_receipts(json_extract(binding,'$.task_id'),json_extract(receipt,'$.source.acquisition_id')) WHERE authority_kind='submission' AND effect_kind='scheduler_transfer';
`

var schedulerDispatchTablesDDL = schedulerReservationDDL + schedulerDispatchExecutionDDL

func hasSchedulerDispatchSchema(tx *sql.Tx) (bool, error) {
	// Either known successor table selects the full successor validation. A
	// missing companion is lost evidence, never an installation opportunity.
	known := false
	for _, object := range []struct{ name, ddl string }{
		{"dispatch_session_reservations", schedulerReservationDDL},
		{"dispatch_lifecycle_handles", schedulerDispatchExecutionDDL},
	} {
		var actual string
		err := tx.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name=?", object.name).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		expected, _, _ := strings.Cut(object.ddl, ";")
		known = known || normalizedDispatchDDL(actual) == normalizedDispatchDDL(expected)
	}
	return known, nil
}

func migrateV67ToV68(tx *sql.Tx) error {
	upgraded, err := hasSchedulerDispatchSchema(tx)
	if err != nil {
		return err
	}
	if upgraded {
		return verifySchedulerDispatchEvidence(tx)
	}
	if err = ensureDispatchSchema(tx, dispatchExecutionAllTablesDDL, dispatchExecutionDeleteTriggerDDL); err != nil {
		return err
	}
	for _, statement := range []string{
		"DROP TRIGGER dispatch_task_delete_guard",
		"ALTER TABLE dispatch_session_reservations RENAME TO dispatch_reservations_before_scheduler",
		"ALTER TABLE dispatch_lifecycle_handles RENAME TO dispatch_handles_before_scheduler",
		"ALTER TABLE dispatch_lifecycle_receipts RENAME TO dispatch_receipts_before_scheduler",
		"DROP INDEX dispatch_reservation_slot",
		"DROP INDEX dispatch_lifecycle_task_owner",
		"DROP INDEX dispatch_execution_task_head",
		schedulerDispatchTablesDDL,
		`INSERT INTO dispatch_session_reservations(preparation_id,request_digest,request,provider_namespace,task_id,repo_root,session_id,ownership_token,state,run_id,abandon_effect_id,created_at,updated_at)
 SELECT preparation_id,request_digest,request,provider_namespace,task_id,repo_root,session_id,ownership_token,state,run_id,abandon_effect_id,created_at,updated_at FROM dispatch_reservations_before_scheduler`,
		`INSERT INTO dispatch_lifecycle_handles(authority_kind,authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at,acquisition_id,expires_at,session_id,holder_kind,claimant,claimed_at)
 SELECT authority_kind,authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at,acquisition_id,expires_at,session_id,holder_kind,claimant,claimed_at FROM dispatch_handles_before_scheduler`,
		`INSERT INTO dispatch_lifecycle_receipts(authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at)
 SELECT authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at FROM dispatch_receipts_before_scheduler`,
		"DROP TABLE dispatch_reservations_before_scheduler",
		"DROP TABLE dispatch_handles_before_scheduler",
		"DROP TABLE dispatch_receipts_before_scheduler",
		dispatchExecutionDeleteTriggerDDL,
	} {
		if _, err = tx.Exec(statement); err != nil {
			return err
		}
	}
	return nil
}

// A modern ledger can retain its physical shape while an older host rewinds
// the version marker. Validate the complete known successor before bypassing
// only the obsolete ledger steps; genuine v61/v62 layouts still run main's
// released migrations byte-for-byte.
func ensureSchedulerDispatchReplay(tx *sql.Tx, from int) (bool, error) {
	if from != 61 && from != 62 {
		return false, nil
	}
	known, err := hasSchedulerDispatchSchema(tx)
	if err != nil || !known {
		return false, err
	}
	return true, verifySchedulerDispatchEvidence(tx)
}

// A recognized successor must retain every protocol object. Verification never
// creates empty replacements for lost effect receipts or reservation history.
func verifySchedulerDispatchEvidence(tx *sql.Tx) error {
	if err := verifyDispatchSchema(tx, schedulerDispatchTablesFor(tx), dispatchExecutionDeleteTriggerDDL); err != nil {
		return &IncompatibleDatabaseError{Detail: "retained dispatch evidence is missing or incompatible: " + err.Error()}
	}
	return nil
}

// Historical task-table rebuilds predate dispatch and can leave unused newer
// scaffolding without its task trigger. Only complete, empty ledger tables may
// return to the pre-dispatch installation path; retained evidence never may.
func preparePreDispatchMigration(tx *sql.Tx, from int) error {
	if from >= 61 {
		return nil
	}
	known, err := hasSchedulerDispatchSchema(tx)
	if err != nil {
		return err
	}
	if known {
		var used int
		if err := tx.QueryRow("SELECT count(*) FROM _weft_meta WHERE key='scheduler_reservation_history'").Scan(&used); err != nil {
			return err
		}
		if used != 0 {
			return verifySchedulerDispatchEvidence(tx)
		}
		if err := verifyDispatchSchema(tx, schedulerDispatchTablesFor(tx), ""); err != nil {
			return &IncompatibleDatabaseError{Detail: "retained dispatch evidence is missing or incompatible: " + err.Error()}
		}
		var retained int
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM dispatch_session_reservations)+EXISTS(SELECT 1 FROM dispatch_lifecycle_handles)+EXISTS(SELECT 1 FROM dispatch_lifecycle_receipts)").Scan(&retained); err != nil {
			return err
		}
		if retained != 0 {
			return verifySchedulerDispatchEvidence(tx)
		}
		for _, q := range []string{"DROP TRIGGER IF EXISTS dispatch_task_delete_guard", "DROP TABLE dispatch_lifecycle_receipts", "DROP TABLE dispatch_lifecycle_handles", "DROP TABLE dispatch_session_reservations"} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
	}
	// Minimal historical stores can predate these prerequisite owners. Establish
	// them before the released dispatch chain creates a trigger that reads them.
	var sessions int
	if err := tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='work_sessions'").Scan(&sessions); err != nil {
		return err
	}
	if sessions == 0 {
		if _, err := tx.Exec(workSessionsSchemaDDL); err != nil {
			return err
		}
	}

	var queue int
	if err := tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='task_queue'").Scan(&queue); err != nil {
		return err
	}
	if queue == 0 {
		const start = "CREATE TABLE IF NOT EXISTS task_queue "
		_, ddl, found := strings.Cut(schema, start)
		if !found {
			return errors.New("canonical queue declaration missing")
		}
		ddl, _, found = strings.Cut(ddl, ";")
		if !found {
			return errors.New("canonical queue declaration incomplete")
		}
		_, err := tx.Exec(start + ddl)
		return err
	}
	return nil
}
