package sqlite

import (
	"path/filepath"
	"strconv"
	"testing"
)

// legacyQuestTablesDDL recreates the pre-v40 quest tables (quests, strands,
// quest_journal) so a v40 database can be rewound to a v39 shape and the
// v39->v40 drop migration exercised. It intentionally inlines a minimal legacy
// shape (the real DDL lived in schema.go before removal) — the migration only
// needs the tables to EXIST to prove the DROP fires.
const legacyQuestTablesDDL = `
CREATE TABLE IF NOT EXISTS quests (
    id              TEXT PRIMARY KEY,
    workstream      TEXT NOT NULL DEFAULT 'main',
    name            TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'active',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_quests_workstream ON quests(workstream);
CREATE TABLE IF NOT EXISTS strands (
    id         TEXT PRIMARY KEY,
    quest_id   TEXT NOT NULL REFERENCES quests(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    status     TEXT NOT NULL DEFAULT 'active',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_strands_quest ON strands(quest_id);
CREATE TABLE IF NOT EXISTS quest_journal (
    id           TEXT PRIMARY KEY,
    quest_id     TEXT NOT NULL REFERENCES quests(id) ON DELETE CASCADE,
    event_type   TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_quest_journal_quest ON quest_journal(quest_id);
`

// TestMigration_V39ToV40DropsQuestTables covers three properties:
//
//	(1) a FRESH v40 database never materializes quests/strands/quest_journal;
//	(2) an existing v39 database carrying quest rows migrates to v40 with all
//	    three quest tables dropped while unrelated SDLC tables survive;
//	(3) the migration is idempotent (re-running the drop is a no-op).
func TestMigration_V39ToV40DropsQuestTables(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	// (1) Fresh schema at the current version must NOT contain the quest tables.
	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	for _, table := range []string{"quests", "strands", "quest_journal"} {
		if count := sqliteMasterCountForTest(t, s1.db, "table", table); count != 0 {
			t.Fatalf("fresh v%d schema unexpectedly contains %q (count=%d)", SchemaVersion, table, count)
		}
	}
	// Sanity: a kept SDLC table and work_sessions ARE present.
	for _, table := range []string{"tasks", "work_logs", "work_sessions"} {
		if count := sqliteMasterCountForTest(t, s1.db, "table", table); count != 1 {
			t.Fatalf("fresh schema missing kept table %q (count=%d)", table, count)
		}
	}

	// Simulate a legacy v39 database: recreate the quest tables, seed a row in
	// each, and rewind the stamped schema_version to 39.
	if _, err := s1.db.Exec(legacyQuestTablesDDL); err != nil {
		t.Fatalf("recreating legacy quest tables: %v", err)
	}
	if _, err := s1.db.Exec(
		`INSERT INTO quests (id, name, created_at, updated_at) VALUES ('q1','legacy quest','t','t')`,
	); err != nil {
		t.Fatalf("seeding quest row: %v", err)
	}
	if _, err := s1.db.Exec(
		`INSERT INTO strands (id, quest_id, name, created_at, updated_at) VALUES ('s1','q1','strand','t','t')`,
	); err != nil {
		t.Fatalf("seeding strand row: %v", err)
	}
	if _, err := s1.db.Exec(
		`INSERT INTO quest_journal (id, quest_id, event_type, created_at) VALUES ('j1','q1','quest_new','t')`,
	); err != nil {
		t.Fatalf("seeding quest_journal row: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '39' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("rewinding schema_version to 39: %v", err)
	}
	_ = s1.Close()

	// (2) Reopening triggers the v39->v40 migration, which must drop all three
	// quest tables and stamp the current version.
	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v39 downgrade should auto-migrate, got error: %v", err)
	}

	var version string
	if err := s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("reading schema_version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version = %q, want %d", version, SchemaVersion)
	}

	for _, table := range []string{"quests", "strands", "quest_journal"} {
		if count := sqliteMasterCountForTest(t, s2.db, "table", table); count != 0 {
			t.Errorf("after v39->v40 migration, %q still present (count=%d), want dropped", table, count)
		}
	}
	// Unrelated SDLC tables (and work_sessions) must survive the migration.
	for _, table := range []string{"tasks", "work_logs", "work_sessions", "designs", "releases"} {
		if count := sqliteMasterCountForTest(t, s2.db, "table", table); count != 1 {
			t.Errorf("migration removed unrelated table %q (count=%d)", table, count)
		}
	}

	// (3) Idempotent: dropping again is a no-op.
	if err := func() error {
		tx, err := s2.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if err := migrateV39ToV40(tx); err != nil {
			return err
		}
		return tx.Commit()
	}(); err != nil {
		t.Errorf("re-running migrateV39ToV40 should be a no-op, got: %v", err)
	}
	_ = s2.Close()
}
