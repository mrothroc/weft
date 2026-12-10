package sqlite

import (
	"database/sql"
	"fmt"
)

func migrateV56ToV57(tx *sql.Tx) error {
	// Retain index definitions, including additional or partial indexes.
	rows, err := tx.Query(`SELECT name,sql FROM sqlite_master WHERE type='index' AND tbl_name='review_results' AND sql IS NOT NULL ORDER BY name`)
	if err != nil {
		return fmt.Errorf("reading review indexes: %w", err)
	}
	var indexDefinitions []string
	indexNames := make(map[string]bool)
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			_ = rows.Close()
			return fmt.Errorf("reading review index definition: %w", err)
		}
		indexDefinitions = append(indexDefinitions, definition)
		indexNames[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("reading review indexes: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("closing review indexes: %w", err)
	}
	statements := []string{
		`CREATE TABLE _review_results_v57_rebuild (
    id            TEXT PRIMARY KEY,
    task_id       TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    release_id    TEXT,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected','structural_precondition_passed','unable_to_evaluate')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    source_sha    TEXT NOT NULL DEFAULT '',
    reviewed_at   TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    evidence_json TEXT NOT NULL DEFAULT '',
    CHECK(task_id IS NOT NULL OR (review_type = 'code' AND release_id IS NOT NULL AND length(release_id) > 0))
);

`,
		`INSERT INTO _review_results_v57_rebuild (rowid,id,task_id,release_id,review_type,verdict,findings_json,source_sha,reviewed_at,created_at,evidence_json)
 SELECT rowid,id,task_id,release_id,review_type,verdict,findings_json,source_sha,reviewed_at,created_at,evidence_json FROM review_results`,
		`DROP TABLE review_results`,
		`ALTER TABLE _review_results_v57_rebuild RENAME TO review_results`,
	}
	// Restore canonical indexes even if a damaged historical database lacks them.
	if !indexNames["idx_review_results_task"] {
		indexDefinitions = append(indexDefinitions, `CREATE INDEX idx_review_results_task ON review_results(task_id)`)
	}
	if !indexNames["idx_review_results_release"] {
		indexDefinitions = append(indexDefinitions, `CREATE INDEX idx_review_results_release ON review_results(release_id,review_type,created_at)`)
	}
	statements = append(statements, indexDefinitions...)
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("migrating structural design review verdicts: %w", err)
		}
	}
	return nil
}
