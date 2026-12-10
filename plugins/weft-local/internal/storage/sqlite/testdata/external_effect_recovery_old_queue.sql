CREATE TABLE IF NOT EXISTS task_queue (
    id               TEXT PRIMARY KEY,
    task_id          TEXT NOT NULL,
    task_spec        BLOB NOT NULL,
    status           TEXT NOT NULL DEFAULT 'pending'
                     CHECK(status IN ('pending', 'leased', 'completed', 'failed')),
    priority         INTEGER NOT NULL DEFAULT 0,
    leased_at        DATETIME,
    leased_by        TEXT,
    lease_expires_at DATETIME,
    project_root     TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    -- appended by v49->v50, before the generation added by v52->v53, so the
    -- fresh column order matches the historical ALTER TABLE ADD COLUMN order.
    terminal_at      DATETIME,
    lease_generation INTEGER NOT NULL DEFAULT 0
                     CHECK(typeof(lease_generation) = 'integer' AND lease_generation >= 0),
    admission_key TEXT,
    admission_digest TEXT,
    run_id TEXT,
    dispatched_at TEXT,
    placement TEXT,
    predecessor_run_id TEXT,
    run_attempt INTEGER CHECK(run_attempt IS NULL OR (typeof(run_attempt)='integer' AND run_attempt>=0)),
    grant_run_contract_version INTEGER CHECK(grant_run_contract_version IS NULL OR grant_run_contract_version IN (1,2)),
    process_drain_hold_required INTEGER NOT NULL DEFAULT 0 CHECK(process_drain_hold_required IN (0,1)),
    process_drain_version INTEGER NOT NULL DEFAULT 0 CHECK(process_drain_version IN (0,1)),
    process_host_json TEXT CHECK((process_drain_version=0 AND process_host_json IS NULL) OR (process_drain_version=1 AND process_host_json IS NOT NULL AND json_valid(process_host_json)))
);

CREATE INDEX IF NOT EXISTS idx_task_queue_status
    ON task_queue(status, priority DESC, created_at);

CREATE INDEX IF NOT EXISTS idx_task_queue_lease_expiry
    ON task_queue(status, lease_expires_at);

CREATE UNIQUE INDEX IF NOT EXISTS idx_task_queue_admission_key ON task_queue(admission_key) WHERE admission_key IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_task_queue_run_id ON task_queue(run_id) WHERE run_id IS NOT NULL;
