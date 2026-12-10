package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// The v60 DDL remains frozen for its historical comparator. Fresh and upgraded
// stores share the following additive fields; obsolete bearer/locator columns
// are inert for v2 and contain empty strings on every new guard.
const adhocV2GuardColumns = `issuer_epoch TEXT NOT NULL DEFAULT '',
lease_fingerprint TEXT NOT NULL DEFAULT '',
provider_namespace TEXT NOT NULL DEFAULT '',
store_id TEXT NOT NULL DEFAULT '',
provider_partition TEXT NOT NULL DEFAULT '',
task_lifetime TEXT NOT NULL DEFAULT '',
task_generation TEXT NOT NULL DEFAULT ''`

var adhocTaskSchemaDDL = strings.Replace(adhocTaskSchemaV60DDL,
	"receipt BLOB NOT NULL\n);", "receipt BLOB NOT NULL,\n"+adhocV2GuardColumns+"\n);", 1) + adhocEffectTablesDDL + adhocEffectTriggersDDL

var adhocReferenceGuardDDL = strings.Split(adhocTaskSchemaDDL, ";")[0]
var adhocReferenceTablesDDL = strings.TrimSuffix(adhocTaskSchemaDDL, adhocEffectTriggersDDL)

const adhocEffectTablesDDL = `CREATE TABLE adhoc_effect_consumptions (
 issuer_id TEXT NOT NULL, reference_id TEXT NOT NULL,
 operation_id TEXT NOT NULL, issuer_epoch TEXT NOT NULL,
 binding_id TEXT NOT NULL, effect_kind TEXT NOT NULL, effect_phase TEXT NOT NULL,
 claims_digest TEXT NOT NULL, request_digest TEXT NOT NULL,
 scope BLOB NOT NULL, outcome TEXT NOT NULL CHECK(outcome IN ('receipt','cancelled')),
 receipt BLOB NOT NULL, committed_at TEXT NOT NULL,
 PRIMARY KEY(issuer_id,reference_id), UNIQUE(issuer_id,operation_id)
);
CREATE UNIQUE INDEX adhoc_effect_single_terminal ON adhoc_effect_consumptions(issuer_id,binding_id)
 WHERE outcome='receipt' AND effect_kind IN ('complete','fail','escalate') AND effect_phase<>'refused';
CREATE TABLE adhoc_task_incarnations (
 task_id TEXT PRIMARY KEY, lifetime TEXT NOT NULL UNIQUE,
 generation INTEGER NOT NULL CHECK(typeof(generation)='integer' AND generation>0)
);
CREATE TABLE adhoc_issuer_provenance (
 issuer_id TEXT NOT NULL, epoch TEXT NOT NULL, key_id TEXT NOT NULL,
 public_key BLOB NOT NULL, PRIMARY KEY(issuer_id,epoch), UNIQUE(key_id)
);
`
const adhocEffectTriggersDDL = `CREATE TRIGGER adhoc_task_incarnation_create AFTER INSERT ON tasks BEGIN
 INSERT INTO adhoc_task_incarnations(task_id,lifetime,generation) VALUES(NEW.id,lower(hex(randomblob(16))),1)
 ON CONFLICT(task_id) DO UPDATE SET lifetime=excluded.lifetime,generation=generation+1;
END;
`

func migrateV63ToV64(tx *sql.Tx) error {
	var actual string
	if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='adhoc_task_guards'`).Scan(&actual); err != nil {
		return err
	}
	if normalizedDispatchDDL(actual) == normalizedDispatchDDL(adhocReferenceGuardDDL) {
		if err := verifyDispatchSchema(tx, adhocReferenceTablesDDL, ""); err != nil {
			return err
		}
		// Historical task rebuilds remove their triggers; upgrade installs the
		// current trigger while retaining and validating the complete ledger.
		return ensureDispatchSchema(tx, "", adhocEffectTriggersDDL)
	}
	if err := verifyDispatchSchema(tx, adhocTaskSchemaV60DDL, ""); err != nil {
		return err
	}
	var guards int
	if err := tx.QueryRow(`SELECT count(*) FROM adhoc_task_guards`).Scan(&guards); err != nil {
		return err
	}
	if guards != 0 {
		return daemonproto.ErrorWithKind("CONFLICT", "ad hoc recovery required: drain reservations with the previous host and provider before upgrade", "adhoc_reference_legacy_recovery_required")
	}
	// The drain predicate proves there are no guard rows to copy or discard.
	// Recreate the empty table with exactly the fresh DDL; retained v1 receipts
	// remain in their separate archival table unchanged.
	if _, err := tx.Exec(`DROP TABLE adhoc_task_guards`); err != nil {
		return err
	}
	if _, err := tx.Exec(adhocReferenceGuardDDL); err != nil {
		return err
	}
	if err := ensureDispatchSchema(tx, adhocEffectTablesDDL, adhocEffectTriggersDDL); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO adhoc_task_incarnations(task_id,lifetime,generation) SELECT id,lower(hex(randomblob(16))),1 FROM tasks WHERE true ON CONFLICT(task_id) DO NOTHING`)
	return err
}

func (s *SQLiteStore) verifyAdhocReferenceSchema() (err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tx.Rollback()) }()
	if err = verifyDispatchSchema(tx, adhocReferenceTablesDDL, adhocEffectTriggersDDL); err != nil {
		return fmt.Errorf("ad hoc reference recovery required: %w", err)
	}
	var legacy int
	if err = tx.QueryRow(`SELECT count(*) FROM adhoc_task_guards WHERE issuer_epoch='' OR lease_token<>'' OR authority_locator<>''`).Scan(&legacy); err != nil {
		return err
	}
	if legacy != 0 {
		return daemonproto.ErrorWithKind("CONFLICT", "ad hoc recovery required: drain reservations with the previous host and provider before upgrade", "adhoc_reference_legacy_recovery_required")
	}
	return nil
}
