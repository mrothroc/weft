PRAGMA foreign_keys=OFF;
BEGIN TRANSACTION;
CREATE TABLE _run_state_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
INSERT INTO _run_state_meta VALUES('schema_version','2');
INSERT INTO _run_state_meta VALUES('store_id','dd5deb84-96ce-4366-bed7-06b971d29cb5');
CREATE TABLE run_states(
 run_id TEXT PRIMARY KEY, schema_version INTEGER NOT NULL, revision INTEGER NOT NULL,
 scope_id TEXT NOT NULL,subject_owner TEXT NOT NULL,subject_store TEXT NOT NULL,task_ref TEXT,
 author_ref TEXT NOT NULL,workflow_name TEXT NOT NULL,workflow_version TEXT NOT NULL,workflow_sha256 TEXT NOT NULL,
 state_json BLOB NOT NULL,updated_at TEXT NOT NULL,handoff_json BLOB);
CREATE INDEX run_states_subject ON run_states(scope_id,subject_owner,subject_store,task_ref);
COMMIT;
