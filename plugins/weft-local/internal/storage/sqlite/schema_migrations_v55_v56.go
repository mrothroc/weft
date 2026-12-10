package sqlite

import (
	"database/sql"
	"fmt"
)

func migrateV55ToV56(tx *sql.Tx) error {
	statements := []string{
		`CREATE TABLE _review_results_v56_rebuild (
    id            TEXT PRIMARY KEY,
    task_id       TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    release_id    TEXT,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    source_sha    TEXT NOT NULL DEFAULT '',
    reviewed_at   TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    evidence_json TEXT NOT NULL DEFAULT '',
    CHECK(task_id IS NOT NULL OR (review_type = 'code' AND release_id IS NOT NULL AND length(release_id) > 0))
);

`,
		`INSERT INTO _review_results_v56_rebuild (rowid,id,task_id,release_id,review_type,verdict,findings_json,source_sha,reviewed_at,created_at)
 SELECT rowid,id,task_id,release_id,review_type,verdict,findings_json,source_sha,reviewed_at,created_at FROM review_results`,
		`DROP TABLE review_results`,
		`ALTER TABLE _review_results_v56_rebuild RENAME TO review_results`,
		`CREATE INDEX idx_review_results_task ON review_results(task_id)`,
		`CREATE INDEX idx_review_results_release ON review_results(release_id,review_type,created_at)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("migrating release review evidence: %w", err)
		}
	}
	return nil
}
