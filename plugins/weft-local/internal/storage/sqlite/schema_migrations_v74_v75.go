package sqlite

import (
	"database/sql"
	"fmt"
	"strings"
)

const externalEffectRecoveryColumn = `external_effect_recovery_state TEXT NOT NULL DEFAULT 'out_of_scope'
	CHECK(external_effect_recovery_state IN ('out_of_scope','evidence_required','pre_entry_verified','held'))`

const grantAcknowledgementColumn = `grant_acknowledgement_state TEXT NOT NULL DEFAULT 'unknown'
	CHECK(grant_acknowledgement_state IN ('unknown','unacknowledged','acknowledged'))`

const preEntryDecisionsDDL = `CREATE TABLE external_effect_pre_entry_decisions (
	run_id TEXT NOT NULL CHECK(length(run_id)>0),
	lease_token TEXT NOT NULL CHECK(length(lease_token)>0),
	lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
	project_root TEXT NOT NULL,
	worktree_path TEXT NOT NULL,
	grant_json TEXT NOT NULL CHECK(json_valid(grant_json)),
	PRIMARY KEY(run_id,lease_token,lease_generation)
)`

const preEntryDecisionRootIndexName = "idx_effect_pre_entry_root"
const preEntryDecisionRootIndex = "CREATE INDEX " + preEntryDecisionRootIndexName + " ON external_effect_pre_entry_decisions (project_root)"

func externalEffectRecoveryColumns() []string {
	return []string{
		externalEffectRecoveryColumn,
		grantAcknowledgementColumn,
		"external_effect_recovery_grant TEXT",
		"external_effect_recovery_reason TEXT",
		"external_effect_recovery_workspace_kind TEXT",
		"external_effect_recovery_runtime_locator TEXT",
	}
}

func init() {
	migrationSteps = append(migrationSteps, declareMigration(74, 75, migrateExternalEffectRecoveryState, preservesTables))
}

func migrateExternalEffectRecoveryState(tx *sql.Tx) error {
	exists, err := tableColumnExists(tx, "task_queue", "external_effect_recovery_state")
	if err != nil {
		return err
	}
	if exists {
		// Restamped stores can already contain decisions for specific grants.
		return verifyExternalEffectRecoveryColumn(tx)
	}
	for _, column := range externalEffectRecoveryColumns() {
		if _, err := tx.Exec("ALTER TABLE task_queue ADD COLUMN " + column); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(preEntryDecisionsDDL); err != nil {
		return err
	}
	if _, err := tx.Exec(preEntryDecisionRootIndex); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE task_queue
		SET external_effect_recovery_state='evidence_required'
		WHERE status NOT IN ('completed','failed') AND NOT (
			lease_generation=0 AND (run_attempt IS 0 OR (run_attempt IS NULL AND leased_at IS NULL))
		)`)
	return err
}

func verifyExternalEffectRecoveryColumn(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var ddl string
	if err := q.QueryRow("SELECT sql FROM sqlite_master WHERE name='task_queue'").Scan(&ddl); err != nil {
		return err
	}
	ddl = normalizedDispatchDDL(ddl)
	for _, column := range externalEffectRecoveryColumns() {
		definition := normalizedDispatchDDL(column)
		_, remaining, found := strings.Cut(ddl, ", "+definition)
		remaining = strings.TrimSpace(remaining)
		// Check the column boundary so additional constraints cannot pass.
		if !found || (remaining != ")" && !strings.HasPrefix(remaining, ",")) {
			name, _, _ := strings.Cut(definition, " ")
			return fmt.Errorf("missing or incompatible external-effect recovery column %s. Move the database aside and recreate the local store", name)
		}
	}
	return verifyPreEntryDecisionsTable(q)
}

func verifyPreEntryDecisionsTable(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var ddl string
	err := q.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='external_effect_pre_entry_decisions'`).Scan(&ddl)
	if err == sql.ErrNoRows || (err == nil && normalizedDispatchDDL(ddl) != normalizedDispatchDDL(preEntryDecisionsDDL)) {
		return fmt.Errorf("missing or incompatible external_effect_pre_entry_decisions table. Move the database aside and recreate the local store")
	}
	if err != nil {
		return err
	}
	err = q.QueryRow("SELECT sql FROM sqlite_master WHERE type='index' AND name=?", preEntryDecisionRootIndexName).Scan(&ddl)
	if err == sql.ErrNoRows || (err == nil && normalizedDispatchDDL(ddl) != normalizedDispatchDDL(preEntryDecisionRootIndex)) {
		return fmt.Errorf("missing or incompatible external-effect recovery index %s. Move the database aside and recreate the local store", preEntryDecisionRootIndexName)
	}
	return err
}
