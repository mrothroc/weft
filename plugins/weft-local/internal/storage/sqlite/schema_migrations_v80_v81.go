package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

const humanDecisionSchemaVersion = worktreeClearanceSchemaVersion + 1

// Run bindings and preparation evidence share the request identity. The
// project path never creates a binding or a prepared intent.
const humanDecisionDDL = `CREATE TABLE human_decision_requests (
 request_id TEXT PRIMARY KEY CHECK(request_id<>''),
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 subject_kind TEXT NOT NULL CHECK(subject_kind IN ('project','run')),
 question TEXT NOT NULL,
 options_json TEXT NOT NULL CHECK(json_valid(options_json) AND json_type(options_json)='array'),
 requested_by TEXT NOT NULL,
 created_at TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','answered','cancelled')),
 revision INTEGER NOT NULL DEFAULT 1 CHECK(revision>0),
 owner_root TEXT, source_id TEXT, task_id TEXT, run_id TEXT, parked_at TEXT,
 source_fingerprint TEXT, escalation_id TEXT, prepared_json TEXT, resolved_at TEXT,
 option_key TEXT, note TEXT, decided_by TEXT, actor TEXT, decided_at TEXT,
 knowledge_decision_id TEXT UNIQUE REFERENCES decisions(id),
 effect TEXT CHECK(effect IN ('recorded','redirected')),
 UNIQUE(owner_root,source_id),
 CHECK((subject_kind='project' AND owner_root IS NULL AND source_id IS NULL AND task_id IS NULL
 AND run_id IS NULL AND parked_at IS NULL AND source_fingerprint IS NULL AND escalation_id IS NULL
 AND prepared_json IS NULL AND resolved_at IS NULL AND (effect IS NULL OR effect='recorded'))
 OR (subject_kind='run' AND owner_root IS NOT NULL AND source_id IS NOT NULL AND task_id IS NOT NULL)),
 CHECK((state='pending' AND actor IS NULL AND decided_at IS NULL AND note IS NULL)
 OR (state<>'pending' AND actor IS NOT NULL AND actor<>'' AND decided_at IS NOT NULL AND note IS NOT NULL AND prepared_json IS NULL)),
 CHECK((state='answered' AND option_key IS NOT NULL AND option_key<>'' AND decided_by IS NOT NULL AND decided_by='human'
 AND knowledge_decision_id IS NOT NULL AND effect IS NOT NULL)
 OR (state<>'answered' AND option_key IS NULL AND decided_by IS NULL AND knowledge_decision_id IS NULL AND effect IS NULL)),
 CHECK(state<>'cancelled' OR subject_kind='project')
) STRICT`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(humanDecisionSchemaVersion-1, humanDecisionSchemaVersion, migrateHumanDecisions, preservesTables))
}

func migrateHumanDecisions(tx *sql.Tx) error {
	err := verifyHumanDecisionSchema(tx)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(humanDecisionDDL); err != nil {
		return fmt.Errorf("create human decision requests: %w", err)
	}
	return verifyHumanDecisionSchema(tx)
}

func verifyHumanDecisionSchema(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var ddl string
	if err := q.QueryRow("SELECT sql FROM sqlite_schema WHERE type='table' AND name='human_decision_requests'").Scan(&ddl); err != nil {
		return fmt.Errorf("read human_decision_requests schema: %w", err)
	}
	if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(humanDecisionDDL) {
		return errors.New("incompatible human_decision_requests table")
	}
	return nil
}
