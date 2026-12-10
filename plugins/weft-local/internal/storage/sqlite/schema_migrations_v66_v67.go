package sqlite

import (
	"database/sql"
	"strings"
)

// Claim history survives task/session deletion. write_permit is private,
// transaction-scoped scaffolding: successful operations always clear it before
// commit; failure or process death rolls back both the permit and the effect.
const decisionClaimsDDL = `CREATE TABLE decision_consumption_claims (
 preparation_id TEXT PRIMARY KEY, decision_id TEXT NOT NULL,
 provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL, task_id TEXT NOT NULL,
 decision_revision TEXT NOT NULL, context_revision TEXT NOT NULL,
 task_revision TEXT NOT NULL, binding BLOB,
 state TEXT NOT NULL CHECK(state IN ('reserved','bound','accepted','released','settled')),
 write_permit INTEGER NOT NULL DEFAULT 0 CHECK(write_permit IN (0,1))
);
CREATE UNIQUE INDEX decision_claim_active_question ON decision_consumption_claims(decision_id) WHERE state IN ('reserved','bound','accepted');
CREATE UNIQUE INDEX decision_claim_active_task ON decision_consumption_claims(task_id) WHERE state IN ('reserved','bound','accepted');
`

var decisionClaimTriggers = []string{
	`CREATE TRIGGER decision_claim_task_update BEFORE UPDATE ON tasks
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;`,
	`CREATE TRIGGER decision_claim_task_delete BEFORE DELETE ON tasks
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;`,
	`CREATE TRIGGER decision_claim_question_update BEFORE UPDATE ON task_decisions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;`,
	`CREATE TRIGGER decision_claim_question_delete BEFORE DELETE ON task_decisions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;`,
	`CREATE TRIGGER decision_claim_question_insert BEFORE INSERT ON task_decisions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=NEW.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;`,
	`CREATE TRIGGER decision_claim_session_insert BEFORE INSERT ON work_sessions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=NEW.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;`,
}
var decisionClaimsSchemaDDL = decisionClaimsDDL + strings.Join(decisionClaimTriggers, "\n")

func migrateV66ToV67(tx *sql.Tx) error {
	if err := ensureDispatchSchema(tx, decisionClaimsDDL, ""); err != nil {
		return err
	}
	return ensureDecisionClaimTriggers(tx)
}
func ensureDecisionClaimTriggers(tx *sql.Tx) error {
	for _, trigger := range decisionClaimTriggers {
		_, tail, _ := strings.Cut(trigger, " ON ")
		table := strings.Fields(tail)[0]
		var present int
		if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			continue
		}
		if err := ensureDispatchSchema(tx, "", trigger); err != nil {
			return err
		}
	}
	return nil
}
func (s *SQLiteStore) verifyDecisionClaimSchema() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = verifyDispatchSchema(tx, decisionClaimsDDL, ""); err != nil {
		return err
	}
	// Historical task rebuilds drop triggers; repair them after those rebuilds.
	if err = ensureDecisionClaimTriggers(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *SQLiteStore) verifyOwnerSchemas() error {
	if err := s.verifyAdhocReferenceSchema(); err != nil {
		return err
	}
	return s.verifyDecisionClaimSchema()
}
