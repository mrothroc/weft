package sqlite

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// plantMalformedRow bypasses the tasks CHECK constraints to insert a dirty row
// for repair transactionality testing. It temporarily rebuilds tasks without
// the lifecycle CHECKs, inserts the row, then restores the table structure
// (leaving the dirty data for the repair function to fix).
// This simulates pre-v25/pre-v31 data that the repair fns target.
func plantMalformedRow(t *testing.T, s *SQLiteStore, id, projectID, status, claimedBy string) {
	t.Helper()

	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=OFF: %v", err)
	}
	_, err := s.db.Exec(`CREATE TABLE _tasks_nock (
		id TEXT PRIMARY KEY, project_id TEXT NOT NULL,
		epic_id TEXT, journey_id TEXT, release_id TEXT,
		title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
		acceptance_criteria TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'todo'
		       CHECK(status IN ('todo','in_progress','blocked','completed','cancelled',
		                        'claimed','needs_design','design_ready','ready_for_implementation',
		                        'escalated')),
		priority TEXT NOT NULL DEFAULT 'medium' CHECK(priority IN ('critical','high','medium','low')),
		assigned_to TEXT NOT NULL DEFAULT '', claimed_by TEXT NOT NULL DEFAULT '',
		claimed_at TEXT, estimated_hours REAL NOT NULL DEFAULT 0 CHECK(estimated_hours >= 0),
		created_at TEXT NOT NULL, updated_at TEXT NOT NULL, completed_at TEXT
	)`)
	if err != nil {
		t.Fatalf("creating nock tasks: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO _tasks_nock (id, project_id, epic_id, journey_id,
		release_id, title, description, acceptance_criteria, status, priority,
		assigned_to, claimed_by, claimed_at, estimated_hours, created_at, updated_at, completed_at)
		SELECT id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by, claimed_at,
		estimated_hours, created_at, updated_at, completed_at FROM tasks`); err != nil {
		t.Fatalf("copying tasks into _tasks_nock: %v", err)
	}
	if _, err := s.db.Exec(`DROP TABLE tasks`); err != nil {
		t.Fatalf("dropping tasks: %v", err)
	}
	if _, err := s.db.Exec(`ALTER TABLE _tasks_nock RENAME TO tasks`); err != nil {
		t.Fatalf("renaming _tasks_nock to tasks: %v", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id)`); err != nil {
		t.Fatalf("creating idx_tasks_epic: %v", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id)`); err != nil {
		t.Fatalf("creating idx_tasks_journey: %v", err)
	}

	_, err = s.db.Exec(`INSERT INTO tasks
		(id, project_id, title, status, priority, claimed_by, claimed_at, created_at, updated_at)
		VALUES (?, ?, 'malformed', ?, 'medium', ?, NULL,
		        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		id, projectID, status, claimedBy)
	if err != nil {
		t.Fatalf("inserting dirty row %s: %v", id, err)
	}
	if _, err := s.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=ON: %v", err)
	}
}

// TestRepairMalformedClaimedTasks_TxRollbackOnAuditFailure verifies that the
// claimed repair wraps its audit INSERT + task UPDATE in a single transaction.
// We drop task_status_log to force the audit INSERT to fail; the test then
// confirms the task row was NOT updated (the rollback worked).
func TestRepairMalformedClaimedTasks_TxRollbackOnAuditFailure(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	_, err = s.db.Exec(`INSERT INTO projects (id, name, status, created_at, updated_at)
		VALUES ('p1', 'test', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("inserting project: %v", err)
	}

	// Plant a malformed claimed row (bypassing CHECK constraints).
	plantMalformedRow(t, s, "t1", "p1", "claimed", "")

	// Drop task_status_log to force audit INSERT failure → rollback.
	_, err = s.db.Exec(`ALTER TABLE task_status_log RENAME TO _task_status_log_bak`)
	if err != nil {
		t.Fatalf("renaming task_status_log: %v", err)
	}
	// Best-effort: runs after every assertion, on a per-test TempDir store nothing reads again.
	defer func() {
		_, _ = s.db.Exec(`ALTER TABLE _task_status_log_bak RENAME TO task_status_log`)
	}()

	repairErr := s.repairMalformedClaimedTasks()
	if repairErr == nil {
		t.Fatal("expected error when task_status_log is missing, got nil")
	}
	if !strings.Contains(repairErr.Error(), "auditing") {
		t.Fatalf("expected error about audit INSERT, got: %v", repairErr)
	}

	// The task must still be 'claimed' (rollback prevented the UPDATE).
	var status string
	err = s.db.QueryRow(`SELECT status FROM tasks WHERE id = 't1'`).Scan(&status)
	if err != nil {
		t.Fatalf("reading task after failed repair: %v", err)
	}
	if status != "claimed" {
		t.Errorf("task status after rollback = %q, want claimed", status)
	}
}

// TestRepairMalformedInProgressTasks_TxRollbackOnAuditFailure mirrors the
// above for the in_progress repair path.
func TestRepairMalformedInProgressTasks_TxRollbackOnAuditFailure(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	_, err = s.db.Exec(`INSERT INTO projects (id, name, status, created_at, updated_at)
		VALUES ('p1', 'test', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("inserting project: %v", err)
	}

	// Plant a stale in_progress row (bypassing CHECK constraints).
	plantMalformedRow(t, s, "t1", "p1", "in_progress", "")

	_, err = s.db.Exec(`ALTER TABLE task_status_log RENAME TO _task_status_log_bak`)
	if err != nil {
		t.Fatalf("renaming task_status_log: %v", err)
	}
	// Best-effort: runs after every assertion, on a per-test TempDir store nothing reads again.
	defer func() {
		_, _ = s.db.Exec(`ALTER TABLE _task_status_log_bak RENAME TO task_status_log`)
	}()

	repairErr := s.repairMalformedInProgressTasks()
	if repairErr == nil {
		t.Fatal("expected error when task_status_log is missing, got nil")
	}

	var status string
	err = s.db.QueryRow(`SELECT status FROM tasks WHERE id = 't1'`).Scan(&status)
	if err != nil {
		t.Fatalf("reading task after failed repair: %v", err)
	}
	if status != "in_progress" {
		t.Errorf("task status after rollback = %q, want in_progress", status)
	}
}

// TestRepairMalformedCompletedTasks_TxRollbackOnAuditFailure mirrors the above for completed.
func TestRepairMalformedCompletedTasks_TxRollbackOnAuditFailure(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	_, err = s.db.Exec(`INSERT INTO projects (id, name, status, created_at, updated_at)
		VALUES ('p1', 'test', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("inserting project: %v", err)
	}

	// Plant a malformed completed row with a lingering claimed_by.
	plantMalformedRow(t, s, "t1", "p1", "completed", "stale-agent")
	// Set completed_at NULL to make it a second type of malformed.
	if _, err := s.db.Exec(`UPDATE tasks SET completed_at = NULL WHERE id = 't1'`); err != nil {
		t.Fatalf("nulling completed_at on t1: %v", err)
	}

	_, err = s.db.Exec(`ALTER TABLE task_status_log RENAME TO _task_status_log_bak`)
	if err != nil {
		t.Fatalf("renaming task_status_log: %v", err)
	}
	// Best-effort: runs after every assertion, on a per-test TempDir store nothing reads again.
	defer func() {
		_, _ = s.db.Exec(`ALTER TABLE _task_status_log_bak RENAME TO task_status_log`)
	}()

	repairErr := s.repairMalformedCompletedTasks()
	if repairErr == nil {
		t.Fatal("expected error when task_status_log is missing, got nil")
	}

	// The claimed_by must still be 'stale-agent' (rollback prevented UPDATE).
	var claimedBy string
	err = s.db.QueryRow(`SELECT claimed_by FROM tasks WHERE id = 't1'`).Scan(&claimedBy)
	if err != nil {
		t.Fatalf("reading task after failed repair: %v", err)
	}
	if claimedBy != "stale-agent" {
		t.Errorf("claimed_by after rollback = %q, want stale-agent", claimedBy)
	}
}

// TestSchema_InProgressCheckConstraint_FreshDB verifies the in_progress CHECK
// is in the fresh DB DDL and is enforced by SQLite.
func TestSchema_InProgressCheckConstraint_FreshDB(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	_, err = s.db.Exec(`INSERT INTO projects (id, name, status, created_at, updated_at)
		VALUES ('p1', 'test', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("inserting project: %v", err)
	}

	// in_progress with empty claimed_by must fail CHECK.
	_, err = s.db.Exec(`INSERT INTO tasks
		(id, project_id, title, status, priority, claimed_by, created_at, updated_at)
		VALUES ('bad', 'p1', 'bad', 'in_progress', 'medium', '',
		        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err == nil {
		t.Fatal("expected CHECK constraint violation, got nil")
	}

	// in_progress with non-empty claimed_by must succeed.
	_, err = s.db.Exec(`INSERT INTO tasks
		(id, project_id, title, status, priority, claimed_by, created_at, updated_at)
		VALUES ('good', 'p1', 'good', 'in_progress', 'medium', 'agent-1',
		        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("well-formed in_progress insert failed: %v", err)
	}
}

// TestMigration_V30ToV31AddsInProgressConstraint verifies that migrating from
// schema v30 to v31 adds the in_progress CHECK constraint.
func TestMigration_V30ToV31AddsInProgressConstraint(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	_, err = s1.db.Exec(`INSERT INTO projects (id, name, status, created_at, updated_at)
		VALUES ('p1', 'test', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("inserting project: %v", err)
	}
	_, err = s1.db.Exec(`INSERT INTO tasks
		(id, project_id, title, status, priority, claimed_by, claimed_at, created_at, updated_at)
		VALUES ('t1', 'p1', 'live task', 'todo', 'medium', '', NULL,
		        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("inserting task: %v", err)
	}

	// Simulate v30: rebuild tasks without the in_progress CHECK.
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=OFF: %v", err)
	}
	_, err = s1.db.Exec(`CREATE TABLE _tasks_v30 (
		id TEXT PRIMARY KEY, project_id TEXT NOT NULL, epic_id TEXT, journey_id TEXT,
		release_id TEXT, title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
		acceptance_criteria TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'todo'
		       CHECK(status IN ('todo','in_progress','blocked','completed','cancelled',
		                        'claimed','needs_design','design_ready','ready_for_implementation',
		                        'escalated')),
		priority TEXT NOT NULL DEFAULT 'medium'
		         CHECK(priority IN ('critical','high','medium','low')),
		assigned_to TEXT NOT NULL DEFAULT '', claimed_by TEXT NOT NULL DEFAULT '',
		claimed_at TEXT, estimated_hours REAL NOT NULL DEFAULT 0 CHECK(estimated_hours >= 0),
		created_at TEXT NOT NULL, updated_at TEXT NOT NULL, completed_at TEXT,
		CHECK(status != 'claimed' OR (trim(claimed_by) != '' AND claimed_at IS NOT NULL)),
		CHECK(status != 'completed' OR (completed_at IS NOT NULL AND trim(claimed_by) = '' AND claimed_at IS NULL))
	)`)
	if err != nil {
		t.Fatalf("creating v30 tasks table: %v", err)
	}
	if _, err := s1.db.Exec(`INSERT INTO _tasks_v30 (id, project_id, epic_id, journey_id,
		release_id, title, description, acceptance_criteria, status, priority,
		assigned_to, claimed_by, claimed_at, estimated_hours, created_at, updated_at, completed_at)
		SELECT id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by, claimed_at,
		estimated_hours, created_at, updated_at, completed_at FROM tasks`); err != nil {
		t.Fatalf("copying tasks into _tasks_v30: %v", err)
	}
	if _, err := s1.db.Exec(`DROP TABLE tasks`); err != nil {
		t.Fatalf("dropping tasks: %v", err)
	}
	if _, err := s1.db.Exec(`ALTER TABLE _tasks_v30 RENAME TO tasks`); err != nil {
		t.Fatalf("renaming _tasks_v30 to tasks: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id)`); err != nil {
		t.Fatalf("creating idx_tasks_epic: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id)`); err != nil {
		t.Fatalf("creating idx_tasks_journey: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '30' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("stamping schema_version=30: %v", err)
	}
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=ON: %v", err)
	}
	_ = s1.Close()

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v30 downgrade should auto-migrate, got error: %v", err)
	}
	defer func() { _ = s2.Close() }()

	// Schema version must be 31.
	var version string
	_ = s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version)
	if version != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema_version = %q, want %d", version, SchemaVersion)
	}

	// in_progress constraint present in DDL.
	var ddl string
	_ = s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&ddl)
	if !strings.Contains(ddl, "status != 'in_progress'") {
		t.Errorf("tasks DDL missing in_progress CHECK constraint after migration from v30")
	}

	// Data survives.
	var count int
	_ = s2.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE id = 't1'`).Scan(&count)
	if count != 1 {
		t.Errorf("task t1 count = %d, want 1 after migration", count)
	}

	// Constraint is enforced.
	_, insertErr := s2.db.Exec(`INSERT INTO tasks
		(id, project_id, title, status, priority, claimed_by, created_at, updated_at)
		VALUES ('bad', 'p1', 'bad', 'in_progress', 'medium', '',
		        '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if insertErr == nil {
		t.Fatal("expected CHECK constraint violation after migration, got nil")
	}
}

// TestRepairGating_SkipsRepairWhenAllConstraintsPresent verifies that
// migrateTasksLifecycleConstraints is a no-op on a fresh DB (all three
// constraints present → repair is never called).
func TestRepairGating_SkipsRepairWhenAllConstraintsPresent(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	// A second call to migrateTasksLifecycleConstraints must succeed without
	// error (and without running any repair queries).
	if err := s.migrateTasksLifecycleConstraints(t.Context()); err != nil {
		t.Fatalf("migrateTasksLifecycleConstraints on fresh DB: %v", err)
	}
}
