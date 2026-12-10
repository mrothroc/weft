package sqlite

import (
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestMigration_V31ToV32AddsWorkSessions is the plugin replay test for the
// work-session table. It simulates a v31 schema by dropping
// the work_session* tables and rewinding _weft_meta.schema_version to "31",
// then reopens the database and asserts that migrateV31ToV32 restores the
// the surviving table, indexes, and CHECK constraint after the full chain.
func TestMigration_V31ToV32AddsWorkSessions(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	// This simulated historical schema predates dispatch receipt ownership.
	for _, stmt := range []string{
		`DROP TRIGGER dispatch_task_delete_guard`,
		`DROP TABLE dispatch_lifecycle_receipts`,
		`DROP TABLE dispatch_lifecycle_handles`,
		`DROP TABLE dispatch_session_reservations`,
		`DROP INDEX IF EXISTS idx_work_session_waivers_session`,
		`DROP INDEX IF EXISTS idx_work_session_primer_refs_session`,
		`DROP INDEX IF EXISTS idx_work_sessions_created_at`,
		`DROP INDEX IF EXISTS idx_work_sessions_repo_root`,
		`DROP INDEX IF EXISTS idx_work_sessions_release`,
		`DROP INDEX IF EXISTS idx_work_sessions_task`,
		`DROP INDEX IF EXISTS idx_work_sessions_agent`,
		`DROP TABLE IF EXISTS work_session_waivers`,
		`DROP TABLE IF EXISTS work_session_primer_refs`,
		`DROP TABLE IF EXISTS work_sessions`,
	} {
		if _, err := s1.db.Exec(stmt); err != nil {
			t.Fatalf("simulating v31 downgrade (%q): %v", stmt, err)
		}
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '31' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("rewinding schema_version to 31: %v", err)
	}
	_ = s1.Close()

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v31 downgrade should auto-migrate, got error: %v", err)
	}
	defer func() { _ = s2.Close() }()

	var version string
	if err := s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("reading schema_version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version = %q, want %d", version, SchemaVersion)
	}

	for _, table := range []string{"work_sessions"} {
		if count := sqliteMasterCountForTest(t, s2.db, "table", table); count != 1 {
			t.Errorf("%s table count = %d, want 1", table, count)
		}
	}

	for _, idx := range []string{
		"idx_work_sessions_agent", "idx_work_sessions_task", "idx_work_sessions_release",
		"idx_work_sessions_repo_root", "idx_work_sessions_created_at",
	} {
		if count := sqliteMasterCountForTest(t, s2.db, "index", idx); count != 1 {
			t.Errorf("index %s count = %d, want 1", idx, count)
		}
	}

	var ddl string
	if err := s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='work_sessions'`).Scan(&ddl); err != nil {
		t.Fatalf("reading work_sessions DDL: %v", err)
	}
	if !strings.Contains(ddl, `CHECK(status IN ('active','ended','abandoned','revoked','cancelled'))`) {
		t.Errorf("work_sessions status CHECK constraint missing from DDL:\n%s", ddl)
	}

	_, err = s2.db.Exec(`INSERT INTO work_sessions (
		id, agent_id, task_id, repo_root, execution_source, status,
		metadata_json, started_at, created_at, updated_at
	) VALUES (
		'ws-migration-smoke', 'migration-smoke', 't1', '/migration-smoke',
		'local', 'active', '{}',
		'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
	)`)
	if err != nil {
		t.Fatalf("post-migration INSERT work_sessions: %v", err)
	}

	_ = s2.Close()
	s3, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("re-open after migration should be a no-op, got error: %v", err)
	}
	defer func() { _ = s3.Close() }()
}

func sqliteMasterCountForTest(t *testing.T, db *sql.DB, typ, name string) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type=? AND name=?`, typ, name).Scan(&count); err != nil {
		t.Fatalf("checking sqlite_master %s %s: %v", typ, name, err)
	}
	return count
}

func columnExistsForTest(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatalf("reading columns for %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			t.Fatalf("scanning columns for %s: %v", table, err)
		}
		if name == column {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating columns for %s: %v", table, err)
	}
	return false
}
