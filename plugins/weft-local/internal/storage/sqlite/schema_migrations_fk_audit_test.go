package sqlite

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestMigrateV23ToV37_PreservesTaskDependencyFKRows is the behavioral
// regression test for the rebuild-migration FK-audit. It seeds
// task_dependencies rows — children of the tasks table via
// `REFERENCES tasks(id) ON DELETE CASCADE` — on a database simulated at schema
// v23, then drives the full v23->SchemaVersion migration walk and asserts ZERO
// data loss.
//
// Why it catches the bug: migrateV23ToV24 rebuilds the tasks table
// (RENAME tasks->tasks_old; CREATE tasks; INSERT..SELECT; DROP tasks_old).
// Under FK enforcement (the store opens with PRAGMA foreign_keys=ON), the
// RENAME rewrites the task_dependencies child references to point at
// tasks_old, and the subsequent DROP TABLE tasks_old cascade-deletes those
// child rows. With the connection-level PRAGMA foreign_keys=OFF guard in
// migrateSchema (matching migrateTasksLifecycleConstraints), the rebuild runs
// with FK enforcement disabled and the child rows survive.
//
// PRAGMA foreign_keys is a no-op inside an active transaction, so the guard
// MUST live on the connection before migrateSchema's transaction opens — not
// inside the per-step migration functions.
func TestMigrateV23ToV37_PreservesTaskDependencyFKRows(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := tmpDir + "/test.db"

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	ctx := context.Background()

	// Seed a project + two tasks, then a dependency edge (taskB depends on
	// taskA). The dependency row is a child of tasks via ON DELETE CASCADE.
	proj, err := s1.CreateProject(ctx, model.CreateProject{Name: "fk-audit-" + t.Name()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	taskA, err := s1.CreateTask(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "task-A (dependency target)",
		Priority:  "medium",
	})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	taskB, err := s1.CreateTask(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "task-B (depends on A)",
		Priority:  "medium",
	})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}
	dep, err := s1.CreateTaskDependency(ctx, model.CreateTaskDependency{
		TaskID:          taskB.ID,
		DependsOnTaskID: taskA.ID,
	})
	if err != nil {
		t.Fatalf("CreateTaskDependency: %v", err)
	}

	// Simulate a genuine v23 database. Stamping schema_version=23 alone is
	// insufficient: the tasks table already carries the post-v24 (widened)
	// status CHECK from createFreshSchema, so migrateV23ToV24's rebuild would
	// still run on the v23 stamp regardless — but to faithfully exercise the
	// rebuild against the pre-v24 shape we rebuild tasks with the narrower
	// (no 'escalated') status CHECK.
	//
	// The fixture itself uses the canonical rename-NEW-into-place rebuild
	// (CREATE temp; copy; DROP tasks; RENAME temp TO tasks) precisely BECAUSE
	// the rename-OLD-away alternative would rewrite the child FK clauses to
	// point at the temp table (legacy_alter_table=OFF) and corrupt the fixture.
	// Done under FK=OFF (connection level, no active transaction) so the DROP
	// doesn't cascade.
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("fixture PRAGMA foreign_keys=OFF: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE TABLE _tasks_v23sim (
		id              TEXT PRIMARY KEY,
		project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		epic_id         TEXT REFERENCES epics(id) ON DELETE SET NULL,
		journey_id      TEXT REFERENCES user_journeys(id) ON DELETE SET NULL,
		release_id      TEXT REFERENCES releases(id) ON DELETE SET NULL,
		title           TEXT NOT NULL,
		description     TEXT NOT NULL DEFAULT '',
		acceptance_criteria TEXT NOT NULL DEFAULT '',
		status          TEXT NOT NULL DEFAULT 'todo'
		                CHECK(status IN ('todo','in_progress','blocked','completed','cancelled',
		                                 'claimed','needs_design','design_ready','ready_for_implementation')),
		priority        TEXT NOT NULL DEFAULT 'medium'
		                CHECK(priority IN ('critical','high','medium','low')),
		assigned_to     TEXT NOT NULL DEFAULT '',
		claimed_by      TEXT NOT NULL DEFAULT '',
		claimed_at      TEXT,
		created_at      TEXT NOT NULL,
		updated_at      TEXT NOT NULL,
		completed_at    TEXT
	)`); err != nil {
		t.Fatalf("fixture create v23 tasks rebuild: %v", err)
	}
	if _, err := s1.db.Exec(`INSERT INTO _tasks_v23sim (
		id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by,
		claimed_at, created_at, updated_at, completed_at
	)
	SELECT
		id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by,
		claimed_at, created_at, updated_at, completed_at
	FROM tasks`); err != nil {
		t.Fatalf("fixture copy tasks into v23 shape: %v", err)
	}
	if _, err := s1.db.Exec(`DROP TABLE tasks`); err != nil {
		t.Fatalf("fixture drop tasks: %v", err)
	}
	if _, err := s1.db.Exec(`ALTER TABLE _tasks_v23sim RENAME TO tasks`); err != nil {
		t.Fatalf("fixture rename rebuild into place: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id)`); err != nil {
		t.Fatalf("fixture idx_tasks_epic: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id)`); err != nil {
		t.Fatalf("fixture idx_tasks_journey: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '23' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("fixture stamp schema_version=23: %v", err)
	}
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("fixture PRAGMA foreign_keys=ON: %v", err)
	}

	// Sanity: the dependency child row exists before the migration walk.
	if got := countTaskDependencyRows(t, s1); got != 1 {
		t.Fatalf("pre-migration task_dependencies count = %d, want 1 (fixture setup failed)", got)
	}
	_ = s1.Close()

	// Reopen — New() runs initSchema, which drives migrateSchema(23) through
	// the full walk to SchemaVersion (exercising the migrateV23ToV24 rebuild).
	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v23 stamp should auto-migrate v23->v%d, got error: %v", SchemaVersion, err)
	}
	defer func() { _ = s2.Close() }()

	// Schema walked all the way up.
	var version string
	if err := s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("reading schema_version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema_version after v23->migration = %q, want %d", version, SchemaVersion)
	}

	// ZERO DATA LOSS: both tasks survived.
	if _, err := s2.GetTask(ctx, taskA.ID); err != nil {
		t.Errorf("taskA lost across migration: %v", err)
	}
	if _, err := s2.GetTask(ctx, taskB.ID); err != nil {
		t.Errorf("taskB lost across migration: %v", err)
	}

	// ZERO DATA LOSS: the task_dependencies FK child row survived the tasks
	// table rebuild. This is the assertion that fails when the FK guard is
	// absent (the DROP TABLE tasks_old cascade deletes it).
	if got := countTaskDependencyRows(t, s2); got != 1 {
		t.Fatalf("post-migration task_dependencies count = %d, want 1 — FK CASCADE deleted the dependency row during the tasks rebuild (missing PRAGMA foreign_keys=OFF guard)", got)
	}

	deps, err := s2.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: taskB.ID})
	if err != nil {
		t.Fatalf("ListTaskDependencies: %v", err)
	}
	if len(deps) != 1 {
		t.Fatalf("ListTaskDependencies len = %d, want 1", len(deps))
	}
	if deps[0].ID != dep.ID || deps[0].TaskID != taskB.ID || deps[0].DependsOnTaskID != taskA.ID {
		t.Errorf("dependency edge corrupted across migration: got %+v, want {ID:%s TaskID:%s DependsOn:%s}",
			deps[0], dep.ID, taskB.ID, taskA.ID)
	}

	// SCHEMA INTEGRITY: the task_dependencies FK clause must still reference
	// `tasks`, not a dropped temp/_old table. With legacy_alter_table=OFF a
	// rename-old-away rebuild rewrites this to the dropped table, leaving a
	// dangling reference. The canonical rename-new-into-place rebuild keeps it
	// pointing at `tasks`.
	var depsDDL string
	if err := s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='task_dependencies'`).Scan(&depsDDL); err != nil {
		t.Fatalf("reading task_dependencies DDL: %v", err)
	}
	if !strings.Contains(depsDDL, "REFERENCES tasks(id)") {
		t.Errorf("task_dependencies FK clause no longer references tasks(id) after migration (dangling FK): %s", depsDDL)
	}
	if strings.Contains(depsDDL, "tasks_old") || strings.Contains(depsDDL, "_tasks_v24_rebuild") {
		t.Errorf("task_dependencies FK clause references a transient rebuild table (dangling FK): %s", depsDDL)
	}

	// SCHEMA INTEGRITY: a full foreign_key_check must report zero violations.
	// This is the assertion that fails when a rebuild leaves child FK DDL
	// pointing at a dropped table — even when the rows themselves survived.
	rows, err := s2.db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var violations int
	for rows.Next() {
		violations++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating foreign_key_check rows: %v", err)
	}
	if violations != 0 {
		t.Errorf("PRAGMA foreign_key_check reported %d violation(s) after v23->v%d migration (dangling/orphaned FK references)", violations, SchemaVersion)
	}
}

// TestMigrateSchema_RestoresForeignKeysOn proves the connection-level FK
// guard in migrateSchema restores PRAGMA foreign_keys=ON after the migration
// completes (defer-restore), so steady-state FK enforcement is unchanged.
// A v36 DB is stamped so migrateSchema runs a single (non-rebuild) step; the
// reopened store must read foreign_keys=1.
func TestMigrateSchema_RestoresForeignKeysOn(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := tmpDir + "/test.db"

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '36' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("stamp schema_version=36: %v", err)
	}
	_ = s1.Close()

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v36 stamp should auto-migrate: %v", err)
	}
	defer func() { _ = s2.Close() }()

	var fk string
	if err := s2.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("reading PRAGMA foreign_keys: %v", err)
	}
	if fk != "1" {
		t.Errorf("PRAGMA foreign_keys after migration = %q, want \"1\" (defer restore failed)", fk)
	}
}

// countTaskDependencyRows returns the total row count of task_dependencies via
// a direct SQL probe (independent of any filter semantics).
func countTaskDependencyRows(t *testing.T, s *SQLiteStore) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM task_dependencies`).Scan(&n); err != nil {
		t.Fatalf("counting task_dependencies: %v", err)
	}
	return n
}
