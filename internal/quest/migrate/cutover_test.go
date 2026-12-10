package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/quest"

	_ "modernc.org/sqlite"
)

// sourceDDL is the legacy weft-local quest schema, inlined here (NOT imported
// from plugins/weft-local) so the cutover package stays core-pure. It mirrors
// plugins/weft-local/internal/storage/sqlite/schema.go for the three quest
// tables plus the _weft_meta marker a real weft.db carries. A work_sessions
// table is included to prove the cutover ignores it.
const sourceDDL = `
CREATE TABLE _weft_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE quests (
    id               TEXT PRIMARY KEY,
    workstream       TEXT NOT NULL DEFAULT 'main',
    name             TEXT NOT NULL,
    description      TEXT DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'active',
    token_budget     INTEGER NOT NULL DEFAULT 0,
    tokens_used      INTEGER NOT NULL DEFAULT 0,
    parent_quest_id  TEXT,
    stack_position   INTEGER,
    summary          TEXT DEFAULT '',
    stowed_at        TEXT,
    archived_at      TEXT,
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    completed_at     TEXT
);

CREATE TABLE strands (
    id               TEXT PRIMARY KEY,
    quest_id         TEXT NOT NULL,
    name             TEXT NOT NULL,
    description      TEXT DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'active',
    token_budget     INTEGER NOT NULL DEFAULT 0,
    tokens_used      INTEGER NOT NULL DEFAULT 0,
    parent_strand_id TEXT,
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    completed_at     TEXT,
    archived_at      TEXT
);

CREATE TABLE quest_journal (
    id           TEXT PRIMARY KEY,
    quest_id     TEXT NOT NULL,
    strand_id    TEXT,
    event_type   TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at   TEXT NOT NULL
);

CREATE TABLE work_sessions (
    id         TEXT PRIMARY KEY,
    task_id    TEXT,
    created_at TEXT NOT NULL
);
`

// seedSource writes a legacy-shaped source DB. The source has FKs OFF (like the
// legacy store when these rows were written), so orphans can exist on disk.
func seedSource(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open source: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(sourceDDL); err != nil {
		t.Fatalf("apply source DDL: %v", err)
	}

	exec := func(q string, args ...any) {
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("seed exec %q: %v", q, err)
		}
	}

	// --- VALID subtree ---
	// q1 (no parent) -> q2 (child of q1). q1 has strand s1 -> child strand s2.
	exec(`INSERT INTO quests (id, workstream, name, status, created_at, updated_at) VALUES
	    ('q1','main','root','active','2023-01-01T00:00:00Z','2023-01-01T00:00:00Z')`)
	exec(`INSERT INTO quests (id, workstream, name, status, parent_quest_id, created_at, updated_at) VALUES
	    ('q2','main','child-of-q1','active','q1','2023-01-02T00:00:00.500000000Z','2023-01-02T00:00:00.500000000Z')`)
	exec(`INSERT INTO strands (id, quest_id, name, status, created_at, updated_at) VALUES
	    ('s1','q1','strand-1','active','2023-01-03T00:00:00Z','2023-01-03T00:00:00Z')`)
	exec(`INSERT INTO strands (id, quest_id, name, status, parent_strand_id, created_at, updated_at) VALUES
	    ('s2','q1','strand-2','active','s1','2023-01-04T00:00:00Z','2023-01-04T00:00:00Z')`)
	// Journal: one with NULL strand, one attached to a valid strand.
	exec(`INSERT INTO quest_journal (id, quest_id, strand_id, event_type, payload_json, created_at) VALUES
	    ('j1','q1',NULL,'quest_new','{}','2023-01-05T00:00:00Z')`)
	exec(`INSERT INTO quest_journal (id, quest_id, strand_id, event_type, payload_json, created_at) VALUES
	    ('j2','q1','s1','quest_side','{"k":"v"}','2023-01-06T00:00:00Z')`)

	// --- ORPHAN subtree (transitive cascade) ---
	// qOrphan has a missing parent_quest_id -> orphan. qOrphanChild is its child
	// -> transitively orphan. sOrphan belongs to qOrphan -> orphan. jOrphanTree
	// belongs to qOrphanChild -> orphan.
	exec(`INSERT INTO quests (id, workstream, name, status, parent_quest_id, created_at, updated_at) VALUES
	    ('qOrphan','main','missing-parent','active','qGHOST','2023-02-01T00:00:00Z','2023-02-01T00:00:00Z')`)
	exec(`INSERT INTO quests (id, workstream, name, status, parent_quest_id, created_at, updated_at) VALUES
	    ('qOrphanChild','main','child-of-orphan','active','qOrphan','2023-02-02T00:00:00Z','2023-02-02T00:00:00Z')`)
	exec(`INSERT INTO strands (id, quest_id, name, status, created_at, updated_at) VALUES
	    ('sOrphan','qOrphan','strand-of-orphan','active','2023-02-03T00:00:00Z','2023-02-03T00:00:00Z')`)
	exec(`INSERT INTO quest_journal (id, quest_id, strand_id, event_type, payload_json, created_at) VALUES
	    ('jOrphanTree','qOrphanChild',NULL,'quest_new','{}','2023-02-04T00:00:00Z')`)

	// --- Direct orphans (the cloud-style FK-orphan journal row) ---
	// jGhost references a quest that does not exist at all.
	exec(`INSERT INTO quest_journal (id, quest_id, strand_id, event_type, payload_json, created_at) VALUES
	    ('jGhost','qGHOST',NULL,'quest_new','{}','2023-02-05T00:00:00Z')`)
	// sGhost references a missing quest directly.
	exec(`INSERT INTO strands (id, quest_id, name, status, created_at, updated_at) VALUES
	    ('sGhost','qGHOST','ghost-strand','active','2023-02-06T00:00:00Z','2023-02-06T00:00:00Z')`)
	// jStrandGhost references a valid quest but a missing strand.
	exec(`INSERT INTO quest_journal (id, quest_id, strand_id, event_type, payload_json, created_at) VALUES
	    ('jStrandGhost','q1','sGHOST','quest_side','{}','2023-02-07T00:00:00Z')`)

	// A work_sessions row that MUST be ignored.
	exec(`INSERT INTO work_sessions (id, task_id, created_at) VALUES ('ws1','t1','2023-03-01T00:00:00Z')`)
}

func TestCutover(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	weft := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weft, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	sourcePath := filepath.Join(weft, "weft.db")
	questPath := filepath.Join(weft, "quest.db")
	backupPath := filepath.Join(weft, "weft.db.backup")
	reportPath := filepath.Join(weft, "quest-cutover-report.json")

	seedSource(t, sourcePath)

	report, err := Cutover(ctx, Options{
		SourceDBPath: sourcePath,
		QuestDBPath:  questPath,
		BackupPath:   backupPath,
		ReportPath:   reportPath,
	})
	if err != nil {
		t.Fatalf("Cutover: %v", err)
	}

	// (a) backup exists.
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("backup not created: %v", err)
	}

	// Open quest.db to inspect the result.
	store, err := quest.NewStore(questPath)
	if err != nil {
		t.Fatalf("open quest.db: %v", err)
	}
	defer func() { _ = store.Close() }()

	// (b) valid rows present with ids + timestamps preserved verbatim.
	validQuestIDs := map[string]bool{"q1": true, "q2": true}
	quests, err := store.ListQuests(ctx)
	if err != nil {
		t.Fatalf("ListQuests: %v", err)
	}
	if len(quests) != len(validQuestIDs) {
		t.Fatalf("quest.db has %d quests, want %d", len(quests), len(validQuestIDs))
	}
	for _, q := range quests {
		if !validQuestIDs[q.ID] {
			t.Fatalf("unexpected quest %q copied", q.ID)
		}
	}
	// q2's fractional-second created_at must survive byte-for-byte.
	assertRawTimestamp(t, questPath, "quests", "q2", "2023-01-02T00:00:00.500000000Z")

	validStrandIDs := map[string]bool{"s1": true, "s2": true}
	gotStrands, err := store.CountStrands(ctx)
	if err != nil {
		t.Fatalf("CountStrands: %v", err)
	}
	if gotStrands != len(validStrandIDs) {
		t.Fatalf("quest.db has %d strands, want %d", gotStrands, len(validStrandIDs))
	}

	// Valid journal: j1, j2 only.
	gotJournal, err := store.CountJournal(ctx)
	if err != nil {
		t.Fatalf("CountJournal: %v", err)
	}
	if gotJournal != 2 {
		t.Fatalf("quest.db has %d journal rows, want 2", gotJournal)
	}

	// (c) foreign_key_check empty.
	viols, err := store.ForeignKeyCheck(ctx)
	if err != nil {
		t.Fatalf("ForeignKeyCheck: %v", err)
	}
	if len(viols) != 0 {
		t.Fatalf("foreign_key_check non-empty: %+v", viols)
	}

	// (d) counts match valid-source counts (report summary).
	wantSummary := map[string]TableSummary{
		"quests":        {Table: "quests", Source: 4, Valid: 2, Orphan: 2},
		"strands":       {Table: "strands", Source: 4, Valid: 2, Orphan: 2},
		"quest_journal": {Table: "quest_journal", Source: 5, Valid: 2, Orphan: 3},
	}
	for _, s := range report.Summary {
		want := wantSummary[s.Table]
		if s != want {
			t.Fatalf("summary[%s] = %+v, want %+v", s.Table, s, want)
		}
	}

	// (e) every orphan id appears in the report file and is ABSENT from quest.db.
	orphanIDs := []string{
		"qOrphan", "qOrphanChild", // orphan quests (missing/transitive parent)
		"sOrphan", "sGhost", // orphan strands
		"jOrphanTree", "jGhost", "jStrandGhost", // orphan journal rows
	}
	reportBytes, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	var onDisk Report
	if err := json.Unmarshal(reportBytes, &onDisk); err != nil {
		t.Fatalf("parse report json: %v", err)
	}
	inReport := map[string]Orphan{}
	for _, o := range onDisk.Orphans {
		inReport[o.ID] = o
	}
	for _, id := range orphanIDs {
		o, ok := inReport[id]
		if !ok {
			t.Fatalf("orphan %q missing from report file", id)
		}
		if len(o.Reasons) == 0 {
			t.Fatalf("orphan %q has no reason recorded", id)
		}
	}
	if len(onDisk.Orphans) != len(orphanIDs) {
		t.Fatalf("report has %d orphans, want %d: %+v", len(onDisk.Orphans), len(orphanIDs), onDisk.Orphans)
	}

	// Absent from quest.db.
	for _, id := range orphanIDs {
		if questRowExists(t, questPath, "quests", id) ||
			questRowExists(t, questPath, "strands", id) ||
			questRowExists(t, questPath, "quest_journal", id) {
			t.Fatalf("orphan %q was inserted into quest.db but should not have been", id)
		}
	}
}

// TestCutoverFailsClosedOnNonEmptyDestination proves a second run refuses to
// clobber a populated quest.db.
func TestCutoverFailsClosedOnNonEmptyDestination(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	weft := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weft, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sourcePath := filepath.Join(weft, "weft.db")
	questPath := filepath.Join(weft, "quest.db")
	seedSource(t, sourcePath)

	if _, err := Cutover(ctx, Options{
		SourceDBPath: sourcePath, QuestDBPath: questPath,
		BackupPath: filepath.Join(weft, "b1"), ReportPath: filepath.Join(weft, "r1.json"),
	}); err != nil {
		t.Fatalf("first cutover: %v", err)
	}

	_, err := Cutover(ctx, Options{
		SourceDBPath: sourcePath, QuestDBPath: questPath,
		BackupPath: filepath.Join(weft, "b2"), ReportPath: filepath.Join(weft, "r2.json"),
	})
	if err == nil {
		t.Fatal("expected second cutover to fail on non-empty destination, got nil")
	}
}

// TestCutoverFailsClosedOnExistingBackup proves it refuses to overwrite a backup.
func TestCutoverFailsClosedOnExistingBackup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	weft := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weft, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sourcePath := filepath.Join(weft, "weft.db")
	seedSource(t, sourcePath)

	backupPath := filepath.Join(weft, "already-there")
	if err := os.WriteFile(backupPath, []byte("x"), 0o644); err != nil {
		t.Fatalf("pre-create backup: %v", err)
	}

	_, err := Cutover(ctx, Options{
		SourceDBPath: sourcePath, QuestDBPath: filepath.Join(weft, "quest.db"),
		BackupPath: backupPath, ReportPath: filepath.Join(weft, "r.json"),
	})
	if err == nil {
		t.Fatal("expected cutover to fail on pre-existing backup, got nil")
	}
}

// TestCutoverFailsClosedOnPathOverlap proves overlapping paths are rejected
// before any file is touched, protecting the read-only-source invariant.
func TestCutoverFailsClosedOnPathOverlap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	weft := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weft, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sourcePath := filepath.Join(weft, "weft.db")
	seedSource(t, sourcePath)

	cases := []struct {
		name string
		opts Options
	}{
		{"quest-db equals source", Options{
			SourceDBPath: sourcePath, QuestDBPath: sourcePath,
			BackupPath: filepath.Join(weft, "b"), ReportPath: filepath.Join(weft, "r.json"),
		}},
		{"report equals backup", Options{
			SourceDBPath: sourcePath, QuestDBPath: filepath.Join(weft, "quest.db"),
			BackupPath: filepath.Join(weft, "same"), ReportPath: filepath.Join(weft, "same"),
		}},
		{"backup equals source", Options{
			SourceDBPath: sourcePath, QuestDBPath: filepath.Join(weft, "quest.db"),
			BackupPath: sourcePath, ReportPath: filepath.Join(weft, "r.json"),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Cutover(ctx, tc.opts); err == nil {
				t.Fatal("expected path-overlap rejection, got nil")
			}
			// The overlap is rejected before any backup/read/write, so no backup
			// file is created and the source is untouched (still 4 quest rows).
			if _, err := os.Stat(tc.opts.BackupPath); err == nil && tc.opts.BackupPath != sourcePath {
				t.Fatalf("backup %q was created despite path-overlap rejection", tc.opts.BackupPath)
			}
			if n := countRows(t, sourcePath, "quests"); n != 4 {
				t.Fatalf("source quests modified: have %d, want 4", n)
			}
		})
	}
}

func countRows(t *testing.T, dbPath, table string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func assertRawTimestamp(t *testing.T, dbPath, table, id, want string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer func() { _ = db.Close() }()
	var got string
	if err := db.QueryRow(`SELECT created_at FROM `+table+` WHERE id = ?`, id).Scan(&got); err != nil {
		t.Fatalf("read %s.%s created_at: %v", table, id, err)
	}
	if got != want {
		t.Fatalf("%s.%s created_at = %q, want %q", table, id, got, want)
	}
}

func questRowExists(t *testing.T, dbPath, table, id string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("count %s.%s: %v", table, id, err)
	}
	return n > 0
}
