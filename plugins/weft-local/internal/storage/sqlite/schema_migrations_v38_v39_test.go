package sqlite

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestMigration_V38ToV39AddsRepoRootIndex(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	if count := sqliteMasterCountForTest(t, s1.db, "index", "idx_work_sessions_repo_root"); count != 1 {
		t.Fatalf("fresh-schema idx_work_sessions_repo_root count = %d, want 1", count)
	}

	if _, err := s1.db.Exec(`DROP INDEX IF EXISTS idx_work_sessions_repo_root`); err != nil {
		t.Fatalf("simulating v38 downgrade (drop index): %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '38' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("rewinding schema_version to 38: %v", err)
	}
	_ = s1.Close()

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v38 downgrade should auto-migrate, got error: %v", err)
	}
	defer func() { _ = s2.Close() }()

	var version string
	if err := s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("reading schema_version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version = %q, want %d", version, SchemaVersion)
	}

	if count := sqliteMasterCountForTest(t, s2.db, "index", "idx_work_sessions_repo_root"); count != 1 {
		t.Errorf("idx_work_sessions_repo_root count = %d, want 1", count)
	}

	var ddl string
	if err := s2.db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type='index' AND name='idx_work_sessions_repo_root'`,
	).Scan(&ddl); err != nil {
		t.Fatalf("reading index DDL: %v", err)
	}
	if !strings.Contains(ddl, "work_sessions") || !strings.Contains(ddl, "repo_root") {
		t.Errorf("index DDL does not reference work_sessions.repo_root: %s", ddl)
	}
}
