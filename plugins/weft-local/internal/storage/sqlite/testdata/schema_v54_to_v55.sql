-- Historical durable completion-lock migration applied after schema_v54.sql.
CREATE TABLE IF NOT EXISTS task_completion_locks (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 locker_id TEXT NOT NULL,
 queue_id TEXT NOT NULL,
 lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
 lease_root TEXT NOT NULL
);

UPDATE _weft_meta SET value='55' WHERE key='schema_version';
