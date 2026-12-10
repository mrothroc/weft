package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const processHoldSchemaDDL = `
CREATE TABLE worker_process_holds (
 hold_id TEXT PRIMARY KEY NOT NULL,
 provider TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 registered_root TEXT NOT NULL,
 host_namespace TEXT NOT NULL,
 queue_id TEXT NOT NULL,
 task_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 run_attempt INTEGER NOT NULL CHECK(typeof(run_attempt)='integer' AND run_attempt>0),
 execution_id TEXT NOT NULL,
 lease_token TEXT NOT NULL,
 lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
 retirement_generation INTEGER NOT NULL CHECK(typeof(retirement_generation)='integer' AND retirement_generation>=lease_generation),
 session_id TEXT NOT NULL,
 workspace_id TEXT NOT NULL,
 workspace_root TEXT NOT NULL,
 material_root TEXT NOT NULL,
 hold_revision INTEGER NOT NULL DEFAULT 1 CHECK(typeof(hold_revision)='integer' AND hold_revision>0),
 capacity_state TEXT NOT NULL DEFAULT 'held' CHECK(capacity_state IN ('held','proven_drained','operator_released_unproven')),
 material_state TEXT NOT NULL DEFAULT 'unknown' CHECK(material_state IN ('unknown','proven_drained')),
 held_at TEXT NOT NULL,
 observed_at TEXT,
 binding_json BLOB NOT NULL CHECK(json_valid(binding_json)),
 process_drain_json TEXT NOT NULL CHECK(json_valid(process_drain_json) AND json_extract(process_drain_json,'$.state')='unknown'),
 checkpoint_state TEXT NOT NULL CHECK(checkpoint_state IN ('absent','retained','unavailable')),
 retained_checkpoint_json BLOB,
 retained_checkpoint_digest TEXT,
 retirement_proof_json TEXT CHECK(retirement_proof_json IS NULL OR json_valid(retirement_proof_json)),
 release_operation_id TEXT UNIQUE,
 release_intent_digest TEXT,
 release_audit_id TEXT UNIQUE,
 release_actor TEXT,
 release_actor_source TEXT,
 release_reason TEXT,
 released_at TEXT,
 release_snapshot_json TEXT,
 release_snapshot_digest TEXT,
 release_queue_effect TEXT,
 release_receipt_json TEXT,
 UNIQUE(provider,queue_id,run_id,run_attempt,lease_generation),
 CHECK((checkpoint_state='retained' AND retained_checkpoint_json IS NOT NULL AND json_valid(retained_checkpoint_json) AND retained_checkpoint_digest IS NOT NULL AND length(retained_checkpoint_digest)=64) OR (checkpoint_state IN ('absent','unavailable') AND retained_checkpoint_json IS NULL AND retained_checkpoint_digest IS NULL)),
 CHECK((release_operation_id IS NULL AND release_intent_digest IS NULL AND release_audit_id IS NULL AND release_actor IS NULL AND release_actor_source IS NULL AND release_reason IS NULL AND released_at IS NULL AND release_snapshot_json IS NULL AND release_snapshot_digest IS NULL AND release_queue_effect IS NULL AND release_receipt_json IS NULL)
 OR (capacity_state='operator_released_unproven' AND release_operation_id IS NOT NULL AND release_intent_digest IS NOT NULL AND release_actor IS NOT NULL AND release_actor_source IS NOT NULL AND release_reason IS NOT NULL AND release_snapshot_json IS NOT NULL AND release_snapshot_digest IS NOT NULL AND release_queue_effect IS NOT NULL AND release_receipt_json IS NOT NULL AND length(release_intent_digest)=64 AND release_audit_id IS NOT NULL AND length(trim(release_actor))>0 AND release_actor_source IN ('local_os_project_owner','authenticated_operator') AND length(trim(release_reason))>0 AND released_at IS NOT NULL AND json_valid(release_snapshot_json) AND length(release_snapshot_digest)=64 AND release_queue_effect IN ('requeued','not_runnable','still_held') AND json_valid(release_receipt_json))),
 CHECK((capacity_state='held' AND material_state='unknown' AND release_operation_id IS NULL AND retirement_proof_json IS NULL)
 OR (capacity_state='operator_released_unproven' AND material_state='unknown' AND release_operation_id IS NOT NULL AND retirement_proof_json IS NULL)
 OR (capacity_state='proven_drained' AND material_state='proven_drained' AND release_operation_id IS NULL AND retirement_proof_json IS NOT NULL))
);
CREATE INDEX process_holds_capacity ON worker_process_holds(provider,worker_id,capacity_state);
CREATE INDEX process_holds_material ON worker_process_holds(provider,host_namespace,material_state,material_root);
CREATE INDEX process_holds_task ON worker_process_holds(task_id,material_state);
`

func migrateV69ToV70(tx *sql.Tx) error {
	// Like v61→v62 ledger replay, a modern ledger can retain its physical shape
	// while an older host rewinds the version marker. Validate the complete known
	// successor before bypassing this obsolete step; genuine v69 still runs it.
	if known, err := ensureProcessHoldSuccessorReplay(tx); err != nil || known {
		return err
	}
	exists, err := tableColumnExists(tx, "task_queue", "process_drain_hold_required")
	if err != nil {
		return err
	}
	if !exists {
		if _, err := tx.Exec("ALTER TABLE task_queue ADD COLUMN process_drain_hold_required INTEGER NOT NULL DEFAULT 0 CHECK(process_drain_hold_required IN (0,1))"); err != nil {
			return err
		}
	}
	if err := ensureDispatchSchema(tx, processHoldSchemaDDL, ""); err != nil {
		return err
	}
	if err := verifyProcessDrainGrantPolicy(tx); err != nil {
		return err
	}
	// Option (c): existing acquisitions and orphan locks remain legacy data.
	// The new column's default is zero; only a later allocation may capture
	// declared-provider hold policy. Migration creates no custody or authority.
	return nil
}

func (s *SQLiteStore) verifyProcessDrainSchema() error {
	tx, err := beginStoreTx(context.Background(), s.db, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := verifyDispatchSchema(tx.Tx, currentProcessHoldSchemaDDL(), ""); err != nil {
		return err
	}
	return verifyProcessDrainGrantPolicy(tx.Tx)
}

func verifyProcessDrainGrantPolicy(tx *sql.Tx) error {
	rows, err := tx.Query("PRAGMA table_info(task_queue)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, required, pk int
		var name, kind string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &required, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "process_drain_hold_required" {
			found = kind == "INTEGER" && required == 1 && defaultValue.Valid && defaultValue.String == "0"
		}
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	var ddl string
	if err := tx.QueryRow("SELECT sql FROM sqlite_master WHERE name='task_queue'").Scan(&ddl); err != nil {
		return err
	}
	if !found || !stringsContainPolicyCheck(ddl) {
		return errors.New("incompatible process-drain grant policy schema")
	}
	return nil
}

func stringsContainPolicyCheck(ddl string) bool {
	return strings.Contains(strings.ToLower(strings.Join(strings.Fields(ddl), "")), "check(process_drain_hold_requiredin(0,1))")
}
