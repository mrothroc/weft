package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

const releaseCodeDeferralsDDL = `CREATE TABLE release_code_review_deferrals (
	release_id TEXT NOT NULL CHECK(length(trim(release_id)) > 0),
	review_result_id TEXT NOT NULL CHECK(length(trim(review_result_id)) > 0),
	review_attempt_id TEXT NOT NULL CHECK(length(trim(review_attempt_id)) > 0),
	finding_id TEXT NOT NULL CHECK(length(trim(finding_id)) > 0),
	task_id TEXT NOT NULL CHECK(length(trim(task_id)) > 0),
	named_test TEXT NOT NULL CHECK(length(trim(named_test)) > 0),
	operator TEXT NOT NULL CHECK(length(trim(operator)) > 0),
	reason TEXT NOT NULL CHECK(length(trim(reason)) > 0),
	deploy_commit TEXT NOT NULL CHECK(length(trim(deploy_commit)) > 0),
	recorded_at TEXT NOT NULL CHECK(length(trim(recorded_at)) > 0),
	PRIMARY KEY (release_id, review_result_id, finding_id)
)`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(75, 76, migrateReleaseCodeDeferrals, preservesTables))
}

func migrateReleaseCodeDeferrals(tx *sql.Tx) error {
	err := verifyReleaseCodeDeferralsSchema(tx)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(releaseCodeDeferralsDDL); err != nil {
		return fmt.Errorf("create release code-review deferral audit table: %w", err)
	}
	return nil
}

func verifyReleaseCodeDeferralsSchema(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var ddl string
	err := q.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name='release_code_review_deferrals'`).Scan(&ddl)
	if err != nil {
		return fmt.Errorf("read release code-review deferral audit schema: %w", err)
	}
	if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(releaseCodeDeferralsDDL) {
		return fmt.Errorf("incompatible release_code_review_deferrals table; restore a compatible local store")
	}
	return nil
}
