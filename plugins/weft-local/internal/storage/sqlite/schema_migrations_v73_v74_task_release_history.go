package sqlite

import (
	"database/sql"
	"fmt"
)

const taskLifecycleHistoryIndex = `CREATE UNIQUE INDEX IF NOT EXISTS idx_task_status_log_lifecycle ON task_status_log(task_id, lifecycle_seq) WHERE lifecycle_seq IS NOT NULL`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(73, 74, migrateTaskReleaseHistory, preservesTables))
}

func migrateTaskReleaseHistory(tx *sql.Tx) error {
	var columns int
	if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info('task_status_log') WHERE name IN ('lifecycle_seq','action_audit')`).Scan(&columns); err != nil {
		return err
	}
	if columns == 2 {
		// Fixtures and restored snapshots can carry the successor shape already.
		return nil
	}
	if columns != 0 {
		return fmt.Errorf("task status history has an incomplete lifecycle audit schema")
	}
	// Freeze stock initial/backlog and terminal status text at cutover, independent of workspace definitions.
	// This over-includes custom initial states, which grants no exemption without claim evidence.
	for _, statement := range []string{
		"ALTER TABLE task_status_log ADD COLUMN lifecycle_seq INTEGER",
		"ALTER TABLE task_status_log ADD COLUMN action_audit TEXT",
		taskLifecycleHistoryIndex,
		`INSERT INTO task_status_log
		    (id, task_id, from_status, to_status, changed_by, changed_at, reason, lifecycle_seq, action_audit)
		  SELECT lower(hex(randomblob(16))), task.id, status, status, 'system', ` + sqlNow + `,
		    'release check grandfathered at storage upgrade', 1,
		    json_object('version', 1, 'event', 'grandfather',
		      'release_check', json_object('release_id', coalesce(release_id, ''), 'outcome', 'grandfathered'),
		      'legacy_source', CASE WHEN trim(claimed_by) <> '' THEN 'current_claim' ELSE 'in_flight_status' END,
		      'legacy_claim_evidence', json(CASE WHEN trim(claimed_by) <> '' OR EXISTS (
		        SELECT 1 FROM task_status_log AS history
		        WHERE history.task_id = task.id AND history.lifecycle_seq IS NULL
		          AND history.to_status IN ('claimed','design_claimed')
		          AND history.from_status <> history.to_status AND trim(history.changed_by) <> ''
		      ) THEN 'true' ELSE 'false' END))
		  FROM tasks AS task
		  WHERE completed_at IS NULL AND status NOT IN ('completed','cancelled')
		    AND (trim(claimed_by) <> '' OR status NOT IN ('todo','needs_design'))`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("installing release check history: %w", err)
		}
	}
	return nil
}
