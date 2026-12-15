package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

// releaseReviewSchemaVersion is this step's schema head. It adds the two
// per-reviewer release-review tables after the human-decision step. It derives
// from the predecessor constant so a renumber cannot leave a literal behind.
const releaseReviewSchemaVersion = humanDecisionSchemaVersion + 1

// releaseReviewAttemptsTableDDL mirrors the live per-reviewer attempt row. An
// admitted attempt has no input digest; binding sets it once.
const releaseReviewAttemptsTableDDL = `CREATE TABLE release_review_attempts (
	sequence INTEGER PRIMARY KEY,
	attempt_id TEXT NOT NULL UNIQUE CHECK(attempt_id<>''),
	project_id TEXT NOT NULL CHECK(project_id<>''),
	release_id TEXT NOT NULL CHECK(release_id<>''),
	slot TEXT NOT NULL CHECK(slot<>''),
	owner_plugin_id TEXT NOT NULL CHECK(owner_plugin_id<>''),
	owner_source TEXT NOT NULL CHECK(owner_source<>''),
	owner_component TEXT NOT NULL CHECK(owner_component<>''),
	adapter_version TEXT NOT NULL DEFAULT '',
	config_sha256 TEXT NOT NULL DEFAULT '',
	policy_sha256 TEXT NOT NULL DEFAULT '',
	request_sha256 TEXT NOT NULL DEFAULT '',
	input_digest TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL CHECK(state IN ('admitted','bound','finalized')),
	result_id TEXT,
	reused_from TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
)`

const releaseReviewAttemptsIndexDDL = `CREATE INDEX idx_release_review_attempts_slot
	ON release_review_attempts(release_id, slot, sequence);
CREATE INDEX idx_release_review_attempts_input
	ON release_review_attempts(release_id, slot, input_digest);`

// releaseReviewDecisionsTableDDL is DDL-only in this step; part 3 writes it.
const releaseReviewDecisionsTableDDL = `CREATE TABLE release_review_decisions (
	sequence INTEGER PRIMARY KEY,
	release_id TEXT NOT NULL CHECK(release_id<>''),
	target TEXT NOT NULL DEFAULT '',
	head_commit TEXT NOT NULL DEFAULT '',
	policy_sha256 TEXT NOT NULL DEFAULT '',
	selected_result_ids TEXT NOT NULL DEFAULT '[]',
	outcome TEXT NOT NULL CHECK(outcome IN ('approved','refused','bypassed')),
	reasons TEXT NOT NULL DEFAULT '[]',
	operator TEXT NOT NULL DEFAULT '',
	bypass_reason TEXT NOT NULL DEFAULT '',
	decided_at TEXT NOT NULL
)`

const releaseReviewDecisionsIndexDDL = `CREATE INDEX idx_release_review_decisions_release
	ON release_review_decisions(release_id, sequence);`

// releaseReviewSchemaDDL is the fresh-store DDL for both tables and their
// indexes.
const releaseReviewSchemaDDL = releaseReviewAttemptsTableDDL + ";\n" +
	releaseReviewAttemptsIndexDDL + "\n" +
	releaseReviewDecisionsTableDDL + ";\n" +
	releaseReviewDecisionsIndexDDL

func init() {
	migrationSteps = append(migrationSteps, declareMigration(releaseReviewSchemaVersion-1, releaseReviewSchemaVersion, migrateReleaseReview, preservesTables))
}

func migrateReleaseReview(tx *sql.Tx) error {
	// A restamped store may already carry the known successor shape added by the
	// v83->v84 step. Accept it without installing anything; the DDL is unchanged.
	if known, err := ensureReleaseReviewSuccessorReplay(tx); err != nil || known {
		return err
	}
	err := verifyReleaseReviewSchema(tx)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(releaseReviewSchemaDDL); err != nil {
		return fmt.Errorf("create release review tables: %w", err)
	}
	return nil
}

// verifyReleaseReviewSchema refuses a partial or divergent table shape. A
// missing table returns sql.ErrNoRows so the migration installs both.
func verifyReleaseReviewSchema(q interface {
	QueryRow(string, ...any) *sql.Row
}) error {
	for _, table := range []struct {
		name string
		ddl  string
	}{
		{"release_review_attempts", releaseReviewAttemptsTableDDL},
		{"release_review_decisions", releaseReviewDecisionsTableDDL},
	} {
		var ddl string
		if err := q.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name=?`, table.name).Scan(&ddl); err != nil {
			return err
		}
		if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(table.ddl) {
			return fmt.Errorf("incompatible %s table; restore a compatible local store", table.name)
		}
	}
	return nil
}
