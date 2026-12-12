package sqlite

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestMigration_HostStampedV33UpgradesToCurrentPluginVersion pins the
// host-to-plugin cohabitation path: a DB carrying the host's v33 work-session
// chronology can be reopened by the plugin migrator and land at the current
// plugin SchemaVersion (asserted against the constant, not a hardcoded number).
func TestMigration_HostStampedV33UpgradesToCurrentPluginVersion(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "host-v33.db")

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	for _, table := range []string{"work_sessions"} {
		if count := sqliteMasterCountForTest(t, s1.db, "table", table); count != 1 {
			t.Fatalf("%s table count before crossover = %d, want 1", table, count)
		}
	}
	hasLockedBy, err := s1.tasksHasLockedBy()
	if err != nil {
		t.Fatalf("tasksHasLockedBy before crossover: %v", err)
	}
	if !hasLockedBy {
		t.Fatal("tasks.locked_by missing before crossover")
	}

	// Simulate a host-stamped v33 DB with host chronology present
	// (work_sessions + locked_by) but without the plugin-only v34/v35 shapes.
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=OFF: %v", err)
	}
	if _, err := s1.db.Exec(`ALTER TABLE review_results RENAME TO _rr_v33sim`); err != nil {
		t.Fatalf("renaming review_results: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE TABLE review_results (
		id            TEXT PRIMARY KEY,
		task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		release_id    TEXT,
		review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
		verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','rejected')),
		findings_json TEXT NOT NULL DEFAULT '[]',
		source_sha    TEXT NOT NULL DEFAULT '',
		reviewed_at   TEXT NOT NULL,
		created_at    TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("creating v33 review_results table: %v", err)
	}
	if _, err := s1.db.Exec(`INSERT INTO review_results (id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at)
		SELECT id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at FROM _rr_v33sim`); err != nil {
		t.Fatalf("copying review_results rows into v33 table: %v", err)
	}
	if _, err := s1.db.Exec(`DROP TABLE _rr_v33sim`); err != nil {
		t.Fatalf("dropping _rr_v33sim: %v", err)
	}

	// The simulated v33 database predates human decisions. Remove the
	// successor table before SQLite rewrites its projects foreign key.
	if _, err := s1.db.Exec(`DROP TABLE human_decision_requests`); err != nil {
		t.Fatalf("removing post-v33 human decisions table: %v", err)
	}

	if _, err := s1.db.Exec(`ALTER TABLE projects RENAME TO _projects_v33sim`); err != nil {
		t.Fatalf("renaming projects: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE TABLE projects (
		id           TEXT PRIMARY KEY,
		name         TEXT NOT NULL,
		description  TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','archived')),
		priority     TEXT NOT NULL DEFAULT 'medium'
		             CHECK(priority IN ('critical','high','medium','low')),
		created_at   TEXT NOT NULL,
		updated_at   TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("creating v33 projects table: %v", err)
	}
	if _, err := s1.db.Exec(`INSERT INTO projects (id, name, description, status, priority, created_at, updated_at)
		SELECT id, name, description, status, priority, created_at, updated_at FROM _projects_v33sim`); err != nil {
		t.Fatalf("copying projects rows into v33 table: %v", err)
	}
	if _, err := s1.db.Exec(`DROP TABLE _projects_v33sim`); err != nil {
		t.Fatalf("dropping _projects_v33sim: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '33' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("stamping schema_version=33: %v", err)
	}
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=ON: %v", err)
	}
	_ = s1.Close()

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after host-stamped v33 should auto-migrate, got error: %v", err)
	}
	defer func() { _ = s2.Close() }()

	var version string
	if err := s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("reading schema_version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version = %q, want %d", version, SchemaVersion)
	}

	var rrDDL string
	if err := s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&rrDDL); err != nil {
		t.Fatalf("reading review_results DDL: %v", err)
	}
	if !strings.Contains(rrDDL, "'escalate'") {
		t.Errorf("review_results DDL missing 'escalate' after crossover: %s", rrDDL)
	}

	if !columnExistsForTest(t, s2.db, "projects", "process_name") {
		t.Error("projects.process_name column missing after crossover")
	}

	var tasksDDL string
	if err := s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&tasksDDL); err != nil {
		t.Fatalf("reading tasks DDL: %v", err)
	}
	for _, needle := range []string{
		"status != 'claimed'",
		"status != 'in_progress'",
		"status != 'completed'",
		"locked_by",
	} {
		if !strings.Contains(tasksDDL, needle) {
			t.Errorf("tasks DDL missing %q after crossover: %s", needle, tasksDDL)
		}
	}
	if strings.Contains(tasksDDL, "status IN ('todo'") {
		t.Errorf("tasks DDL still has closed status enum CHECK after crossover: %s", tasksDDL)
	}
}
