package sqlite

import "database/sql"

// These tables are inert until the explicit ownership cutover. No foreign key
// to a task, queue row or session may shorten immutable evidence retention.
const decisionRepositoryDDL = `CREATE TABLE task_decisions (
 id TEXT PRIMARY KEY, provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL,
 task_id TEXT NOT NULL, revision TEXT NOT NULL, outcome_id TEXT NOT NULL,
 created_at TEXT NOT NULL, resolved_at TEXT, worktree_path TEXT NOT NULL,
 consumption_state TEXT NOT NULL CHECK(consumption_state IN ('unclaimed','reserved','accepted','settled')),
 tie_order INTEGER NOT NULL, record BLOB NOT NULL,
 UNIQUE(provider_namespace,repo_root,tie_order)
);
CREATE TABLE task_decision_revisions (
 decision_id TEXT NOT NULL, revision TEXT NOT NULL,
 PRIMARY KEY(decision_id,revision)
);
CREATE UNIQUE INDEX decision_outcome ON task_decisions(provider_namespace,outcome_id) WHERE outcome_id<>'';
CREATE INDEX decision_task_history ON task_decisions(provider_namespace,repo_root,task_id,created_at,tie_order);
CREATE TABLE decision_run_authorizations (
 provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL,
 admission_key TEXT NOT NULL, run_id TEXT NOT NULL,
 PRIMARY KEY(provider_namespace,repo_root,admission_key,run_id),
 UNIQUE(provider_namespace,repo_root,run_id)
);
CREATE TABLE decision_selection_authorizations (
 receipt_id TEXT PRIMARY KEY, provider_namespace TEXT NOT NULL,
 repo_root TEXT NOT NULL, admission_key TEXT NOT NULL, run_id TEXT NOT NULL,
 attempt TEXT NOT NULL, outcome_id TEXT NOT NULL, event_id TEXT NOT NULL,
 sequence TEXT NOT NULL, event_digest TEXT NOT NULL, publication_digest TEXT NOT NULL,
 source BLOB NOT NULL, receipt BLOB NOT NULL,
 UNIQUE(provider_namespace,repo_root,admission_key,run_id,attempt),
 UNIQUE(provider_namespace,event_id), UNIQUE(provider_namespace,outcome_id)
);
CREATE TABLE decision_publication_receipts (
 receipt_id TEXT PRIMARY KEY, provider_namespace TEXT NOT NULL,
 outcome_id TEXT NOT NULL, decision_id TEXT NOT NULL, receipt BLOB NOT NULL,
 UNIQUE(provider_namespace,outcome_id)
);
CREATE TABLE decision_settlement_receipts (
 authority_id TEXT NOT NULL, scope TEXT NOT NULL, admission_key TEXT NOT NULL,
 run_id TEXT NOT NULL, effect_id TEXT NOT NULL, receipt BLOB NOT NULL,
 PRIMARY KEY(authority_id,scope,admission_key,run_id,effect_id)
);
`

func migrateV65ToV66(tx *sql.Tx) error {
	// The existing installer validates present definitions, repairs missing
	// objects and is safe for old stamps and walks before task_queue existed.
	return ensureDispatchSchema(tx, decisionRepositoryDDL, "")
}
