package sqlite

import (
	"database/sql"
	"errors"
	"strings"
)

// Retained evidence is not pruned here. Reclaim is owned by the follow-up
// "Bound lifetime-retained dispatch receipts, reservation tombstones and host journal rows".
// Keep the existing reservation owner. Only the two shared ledger tables change.
var dispatchExecutionSchemaDDL = strings.Split(dispatchLifecycleTablesDDL, "CREATE TABLE dispatch_lifecycle_handles")[0] + dispatchExecutionTablesDDL + dispatchExecutionDeleteTriggerDDL

// Validation and repair use the same complete tables as fresh initialization.
var dispatchExecutionAllTablesDDL = strings.TrimSuffix(dispatchExecutionSchemaDDL, dispatchExecutionDeleteTriggerDDL)

const dispatchExecutionTablesDDL = `CREATE TABLE dispatch_lifecycle_handles (
 authority_kind TEXT NOT NULL DEFAULT 'submission' CHECK(authority_kind IN ('submission','task_execution')),
 authority_id TEXT NOT NULL, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 generation INTEGER NOT NULL CHECK(generation>0), claim_id TEXT NOT NULL,
 handle_token TEXT NOT NULL UNIQUE, binding BLOB NOT NULL, binding_digest TEXT NOT NULL,
 run_id TEXT, provider_namespace TEXT NOT NULL, task_id TEXT NOT NULL,
 owns_task INTEGER NOT NULL DEFAULT 0 CHECK(owns_task IN (0,1)),
 phase TEXT NOT NULL, updated_at TEXT NOT NULL,
 acquisition_id TEXT, expires_at TEXT, session_id TEXT,
 holder_kind TEXT NOT NULL DEFAULT 'none' CHECK(holder_kind IN ('none','scheduler','interactive')),
 claimant TEXT, claimed_at TEXT,
 PRIMARY KEY(authority_kind,authority_id,authority_scope,operation_key),
 CHECK((authority_kind='submission' AND run_id IS NOT NULL AND acquisition_id IS NULL AND expires_at IS NULL AND session_id IS NULL AND holder_kind='none' AND phase IN ('open','rejecting','rejected','accepted') AND (owns_task=0 OR phase IN ('open','rejecting'))) OR
 (authority_kind='task_execution' AND run_id IS NULL AND acquisition_id=claim_id AND acquisition_id IS NOT NULL AND owns_task=0 AND phase IN ('active','settled','revoked','released') AND
 ((holder_kind='scheduler' AND expires_at IS NOT NULL AND claimant IS NOT NULL AND claimed_at IS NOT NULL) OR
 (holder_kind='interactive' AND phase='active' AND expires_at IS NULL AND claimant IS NOT NULL AND claimed_at IS NOT NULL) OR
 (holder_kind='none' AND phase IN ('settled','released')))))
);
CREATE UNIQUE INDEX dispatch_lifecycle_task_owner ON dispatch_lifecycle_handles(task_id) WHERE owns_task=1;
CREATE UNIQUE INDEX dispatch_execution_task_head ON dispatch_lifecycle_handles(task_id) WHERE authority_kind='task_execution';
CREATE TABLE dispatch_lifecycle_receipts (
 authority_kind TEXT NOT NULL DEFAULT 'submission' CHECK(authority_kind IN ('submission','task_execution')),
 authority_id TEXT NOT NULL, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 run_id TEXT, acquisition_id TEXT, subject_id TEXT NOT NULL, effect_slot TEXT NOT NULL,
 effect_kind TEXT NOT NULL, effect_id TEXT NOT NULL UNIQUE, command_digest TEXT NOT NULL,
 applied_generation INTEGER NOT NULL CHECK(applied_generation>0),
 binding BLOB NOT NULL, request_digest TEXT NOT NULL, receipt BLOB NOT NULL, acknowledged_at TEXT NOT NULL,
 PRIMARY KEY(authority_kind,authority_id,authority_scope,operation_key,subject_id,effect_slot),
 CHECK((authority_kind='submission' AND run_id IS NOT NULL AND acquisition_id IS NULL AND subject_id=run_id AND effect_slot=effect_kind AND effect_kind IN ('reopen','restore','abandon','seal_rejected','acceptance')) OR
 (authority_kind='task_execution' AND run_id IS NULL AND acquisition_id IS NOT NULL AND subject_id=acquisition_id AND effect_kind IN ('complete','fail','escalate','progress','workflow_state','gate_evaluation','session_begin') AND
 ((effect_kind IN ('complete','fail','escalate') AND effect_slot='terminal') OR (effect_kind NOT IN ('complete','fail','escalate') AND effect_slot=effect_kind||':'||effect_id))))
);`

var dispatchExecutionDeleteTriggerDDL = strings.Replace(dispatchTaskDeleteTriggerDDL, "h.owns_task=1", "(h.owns_task=1 OR (h.authority_kind='task_execution' AND h.holder_kind<>'none'))", 1)

// This is a shape selector, not a compatibility exemption. The caller must
// still validate every table, index and trigger against the selected schema.
func hasDispatchExecutionHandle(tx *sql.Tx) (bool, error) {
	var actual string
	err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='dispatch_lifecycle_handles'`).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	expected, _, _ := strings.Cut(dispatchExecutionTablesDDL, ";")
	return normalizedDispatchDDL(actual) == normalizedDispatchDDL(expected), nil
}

func migrateV62ToV63(tx *sql.Tx) error {
	execution, err := hasDispatchExecutionHandle(tx)
	if err != nil {
		return err
	}
	if execution {
		return ensureDispatchSchema(tx, dispatchExecutionAllTablesDDL, dispatchExecutionDeleteTriggerDDL)
	}
	// Validate the source before rebuilding. Never project an unknown shape
	// through the named-column copy and silently discard its extra fields.
	if err := ensureDispatchSchema(tx, dispatchLifecycleTablesDDL, dispatchTaskDeleteTriggerDDL); err != nil {
		return err
	}
	// With legacy_alter_table OFF, only the dropped guard may reference these tables (TestDispatchLedgerRebuildReferences).
	for _, statement := range []string{
		`DROP TRIGGER dispatch_task_delete_guard`,
		`ALTER TABLE dispatch_lifecycle_handles RENAME TO dispatch_handles_before_execution`,
		`ALTER TABLE dispatch_lifecycle_receipts RENAME TO dispatch_receipts_before_execution`,
		`DROP INDEX dispatch_lifecycle_task_owner`,
		dispatchExecutionTablesDDL,
		`INSERT INTO dispatch_lifecycle_handles(authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at)
 SELECT authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at FROM dispatch_handles_before_execution`,
		`INSERT INTO dispatch_lifecycle_receipts(authority_id,authority_scope,operation_key,run_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at)
 SELECT authority_id,authority_scope,operation_key,run_id,run_id,effect_kind,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at FROM dispatch_receipts_before_execution`,
		`DROP TABLE dispatch_handles_before_execution`,
		`DROP TABLE dispatch_receipts_before_execution`,
		dispatchExecutionDeleteTriggerDDL,
	} {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return nil
}
