package sqlite

import (
	"database/sql"
	"errors"
)

const continuationSchemaVersion = releaseReviewSchemaVersion + 1
const continuationDDL = `CREATE TABLE run_continuations (
 request_id TEXT PRIMARY KEY REFERENCES human_decision_requests(request_id),
 predecessor TEXT NOT NULL UNIQUE,
 task_id TEXT NOT NULL REFERENCES tasks(id),
 authorization TEXT NOT NULL UNIQUE,
 plan_json TEXT NOT NULL,
 task_stamp TEXT NOT NULL,
 claim TEXT NOT NULL,
 answer_digest TEXT NOT NULL,
 target_run TEXT UNIQUE,
 binding_json TEXT,
 CHECK ((target_run IS NULL AND binding_json IS NULL) OR
        (target_run IS NOT NULL AND target_run<>predecessor AND binding_json IS NOT NULL))
) STRICT`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(continuationSchemaVersion-1, continuationSchemaVersion, migrateContinuations, preservesTables))
}
func migrateContinuations(tx *sql.Tx) error {
	var ddl string
	err := tx.QueryRow("SELECT sql FROM sqlite_schema WHERE type='table' AND name='run_continuations'").Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.Exec(continuationDDL)
		return err
	}
	if err != nil {
		return err
	}
	if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(continuationDDL) {
		return errors.New("incompatible run_continuations table")
	}
	return nil
}
