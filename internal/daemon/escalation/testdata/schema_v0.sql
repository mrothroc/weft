
CREATE TABLE IF NOT EXISTS escalations (
    id              TEXT PRIMARY KEY,
    task_id         TEXT NOT NULL,
    question        TEXT NOT NULL,
    options_json    TEXT NOT NULL DEFAULT '[]',
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    created_at      TEXT NOT NULL,
    resolved_at     TEXT,
    answer          TEXT NOT NULL DEFAULT '',
    resolved_by     TEXT NOT NULL DEFAULT '',
    executor_name   TEXT NOT NULL DEFAULT '',
    context_summary TEXT NOT NULL DEFAULT '',
    worktree_path   TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_escalations_task ON escalations(task_id);
CREATE INDEX IF NOT EXISTS idx_escalations_pending ON escalations(resolved_at) WHERE resolved_at IS NULL;

CREATE TABLE IF NOT EXISTS _escalation_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
