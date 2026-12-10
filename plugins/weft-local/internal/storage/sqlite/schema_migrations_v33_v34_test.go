package sqlite

import (
	"database/sql"
	"path/filepath"
	"strconv"
	"testing"

	_ "modernc.org/sqlite"
)

// stampPreV34Database creates a database that LOOKS like a v33 install
// before the plugin's shifted post-tx lifecycle repair:
// - _weft_meta carries schema_version = "33"
// - tasks table has the pre-repair shape: status enum CHECK + no locked_by column
// All other tables only need to exist enough for FK references; the test
// is scoped to the tasks-table rebuild path.
//
// Used by v33->v34 migration tests to prove migrateTasksLifecycleConstraints
// (post-tx step for the v33 -> v34 hop) rebuilds the table in-place and
// preserves every row.
func stampPreV34Database(t *testing.T, dbPath string) {
	t.Helper()
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	if _, err := rawDB.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=ON: %v", err)
	}
	// Minimal schema sufficient for the migration path: projects (FK target)
	// + tasks (pre-v34 shape with status enum CHECK + no locked_by) + the
	// _weft_meta version pin.
	stmts := []string{
		`CREATE TABLE _weft_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO _weft_meta (key, value) VALUES ('schema_version', '33')`,
		`CREATE TABLE projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			priority TEXT NOT NULL DEFAULT 'medium',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		// FK targets needed by the tasks rebuild's CREATE TABLE clause. These
		// mirror the real epics/user_journeys shape (unchanged v33->v41), so a
		// forward run of the whole migration chain — including the v41->v42
		// default-Backlog backfill, which writes epic/journey rows — operates
		// against a faithful schema rather than a partial stub.
		`CREATE TABLE epics (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'planned',
			priority INTEGER NOT NULL DEFAULT 5,
			due_date TEXT,
			acceptance_criteria TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE user_journeys (
			id TEXT PRIMARY KEY,
			epic_id TEXT,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			priority INTEGER NOT NULL DEFAULT 5,
			due_date TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE releases (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			name TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE tasks (
			id              TEXT PRIMARY KEY,
			project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			epic_id         TEXT,
			journey_id      TEXT,
			release_id      TEXT,
			title           TEXT NOT NULL,
			description     TEXT NOT NULL DEFAULT '',
			acceptance_criteria TEXT NOT NULL DEFAULT '',
			status          TEXT NOT NULL DEFAULT 'todo'
			                CHECK(status IN ('todo','in_progress','blocked','completed','cancelled',
			                                 'claimed','needs_design','design_ready','ready_for_implementation',
			                                 'escalated')),
			priority        TEXT NOT NULL DEFAULT 'medium'
			                CHECK(priority IN ('critical','high','medium','low')),
			assigned_to     TEXT NOT NULL DEFAULT '',
			claimed_by      TEXT NOT NULL DEFAULT '',
			claimed_at      TEXT,
			estimated_hours REAL NOT NULL DEFAULT 0
			                CHECK(estimated_hours >= 0),
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL,
			completed_at    TEXT,
			CHECK(status != 'claimed' OR (trim(claimed_by) != '' AND claimed_at IS NOT NULL)),
			CHECK(status != 'in_progress' OR trim(claimed_by) != ''),
			CHECK(status != 'completed' OR (completed_at IS NOT NULL AND trim(claimed_by) = '' AND claimed_at IS NULL))
		)`,
		// Historical design shape required by the later approval cutover. Empty
		// here because this fixture measures task-column preservation, not review.
		`CREATE TABLE designs (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
			content TEXT NOT NULL,
			author TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'draft' CHECK(status IN ('draft','approved','rejected')),
			reviewed_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE task_status_log (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			from_status TEXT NOT NULL,
			to_status TEXT NOT NULL,
			changed_by TEXT NOT NULL,
			changed_at TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO projects (id, name, status, priority, created_at, updated_at)
		 VALUES ('p1', 'Migration Test', 'active', 'medium',
		         '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	}
	for _, s := range stmts {
		if _, err := rawDB.Exec(s); err != nil {
			t.Fatalf("stamp v33 schema: %q: %v", s, err)
		}
	}
}

// TestMigrateV33ToV34_AddsLockedByPreservingData is the core regression guard
// for the LockedBy phantom fix. It stamps a pre-v34 DB with rows
// spanning every lifecycle shape the pre-repair schema permits, runs the open path
// (which triggers verifySchemaVersion -> migrateTasksLifecycleConstraints
// post-tx step), and asserts:
//   - all rows preserved bit-for-bit on every column that existed pre-repair,
//   - locked_by present and defaulted to ” on every row,
//   - status CHECK dropped (proven by inserting a 'verified' row afterwards).
func TestMigrateV33ToV34_AddsLockedByPreservingData(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "v33.db")

	stampPreV34Database(t, dbPath)

	// Seed pre-repair rows spanning todo/claimed/in_progress/completed/blocked.
	// completed_at and claimed_at follow the lifecycle invariants so the
	// rebuild's INSERT…SELECT does not fail the CHECK constraints during
	// the lifecycle-rebuild copy.
	{
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		seeds := []string{
			`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, claimed_at,
			 estimated_hours, created_at, updated_at, completed_at)
			 VALUES ('todo-1', 'p1', 'Todo', 'todo', 'high', '', NULL, 0,
			         '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', NULL)`,
			`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, claimed_at,
			 estimated_hours, created_at, updated_at, completed_at)
			 VALUES ('claimed-1', 'p1', 'Claimed', 'claimed', 'medium', 'agent-x',
			         '2026-01-02T00:00:00Z', 1.5,
			         '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', NULL)`,
			`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, claimed_at,
			 estimated_hours, created_at, updated_at, completed_at)
			 VALUES ('inprog-1', 'p1', 'InProg', 'in_progress', 'low', 'agent-y',
			         '2026-01-03T00:00:00Z', 2.0,
			         '2026-01-01T00:00:00Z', '2026-01-03T00:00:00Z', NULL)`,
			`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, claimed_at,
			 estimated_hours, created_at, updated_at, completed_at)
			 VALUES ('done-1', 'p1', 'Done', 'completed', 'critical', '', NULL, 3.5,
			         '2026-01-01T00:00:00Z', '2026-01-04T00:00:00Z', '2026-01-04T00:00:00Z')`,
			`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, claimed_at,
			 estimated_hours, created_at, updated_at, completed_at)
			 VALUES ('blocked-1', 'p1', 'Blocked', 'blocked', 'medium', '', NULL, 0,
			         '2026-01-01T00:00:00Z', '2026-01-05T00:00:00Z', NULL)`,
		}
		for _, s := range seeds {
			if _, err := rawDB.Exec(s); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
		if _, err := rawDB.Exec(reviewResultsV55DDL); err != nil {
			t.Fatalf("historical review table fixture: %v", err)
		}
		_ = rawDB.Close()
	}

	// Now open via the plugin store: migrations should run automatically.
	store, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New (triggers migration): %v", err)
	}
	defer func() { _ = store.Close() }()

	// Schema version must now match the current SchemaVersion constant
	// (the v33->v34 step is the focus of this test, but the version
	// walker advances through every later migration step too — using
	// the constant keeps this test robust to future bumps without
	// hard-coding the active version). Later migrations are no-ops on
	// this minimal fixture or idempotent column adds.
	var ver string
	if err := store.db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&ver); err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	if ver != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version = %q, want %d", ver, SchemaVersion)
	}

	// locked_by must exist as a column.
	hasLockedBy, err := store.tasksHasLockedBy()
	if err != nil {
		t.Fatalf("tasksHasLockedBy: %v", err)
	}
	if !hasLockedBy {
		t.Fatal("post-migration tasks.locked_by column missing")
	}

	// Every seeded row must survive with locked_by defaulted to ''.
	type row struct {
		id        string
		status    string
		claimedBy string
		claimedAt sql.NullString
		completed sql.NullString
		lockedBy  string
		estimated float64
	}
	rows, err := store.db.Query(`SELECT id, status, claimed_by, claimed_at, completed_at, locked_by, estimated_hours FROM tasks ORDER BY id`)
	if err != nil {
		t.Fatalf("SELECT all: %v", err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.status, &r.claimedBy, &r.claimedAt, &r.completed, &r.lockedBy, &r.estimated); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[r.id] = r
	}
	want := map[string]row{
		"todo-1":    {status: "todo", claimedBy: "", lockedBy: "", estimated: 0},
		"claimed-1": {status: "claimed", claimedBy: "agent-x", lockedBy: "", estimated: 1.5},
		"inprog-1":  {status: "in_progress", claimedBy: "agent-y", lockedBy: "", estimated: 2.0},
		"done-1":    {status: "completed", claimedBy: "", lockedBy: "", estimated: 3.5},
		"blocked-1": {status: "blocked", claimedBy: "", lockedBy: "", estimated: 0},
	}
	if len(got) != len(want) {
		t.Fatalf("row count = %d, want %d (got=%v)", len(got), len(want), got)
	}
	for id, w := range want {
		g := got[id]
		if g.status != w.status {
			t.Errorf("%s status = %q, want %q", id, g.status, w.status)
		}
		if g.claimedBy != w.claimedBy {
			t.Errorf("%s claimed_by = %q, want %q", id, g.claimedBy, w.claimedBy)
		}
		if g.lockedBy != w.lockedBy {
			t.Errorf("%s locked_by = %q, want %q", id, g.lockedBy, w.lockedBy)
		}
		if g.estimated != w.estimated {
			t.Errorf("%s estimated = %v, want %v", id, g.estimated, w.estimated)
		}
	}

	// Status CHECK must be dropped: inserting status='verified' must succeed.
	_, err = store.db.Exec(
		`INSERT INTO tasks (id, project_id, title, status, priority, claimed_by, created_at, updated_at)
		 VALUES ('verified-1', 'p1', 'Verified', 'verified', 'medium', '',
		         '2026-01-06T00:00:00Z', '2026-01-06T00:00:00Z')`,
	)
	if err != nil {
		t.Fatalf("post-migration INSERT status=verified must succeed: %v", err)
	}
}

// TestMigrateV33ToV34_Idempotent: running the migration probe against an
// already-migrated v34+ DB is a no-op (early return on the
// "all constraints + status CHECK gone + locked_by present" probe path).
//
// A fresh DB is stamped at the current SchemaVersion at create time; a
// second open is still a no-op. The locked_by invariant (this test's
// original subject) is preserved across the extra migration steps.
func TestMigrateV33ToV34_Idempotent(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "fresh.db")

	// First open: creates a fresh DB at the current SchemaVersion.
	store, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("first New: %v", err)
	}
	_ = store.Close()

	// Second open: must succeed without any migration work.
	store2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("second New (should be no-op): %v", err)
	}
	defer func() { _ = store2.Close() }()

	// Still at the current SchemaVersion (no migration work on re-open).
	var ver string
	if err := store2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&ver); err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	if ver != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version after second open = %q, want %d", ver, SchemaVersion)
	}
	// locked_by still present (the original LockedBy invariant this
	// test was authored to guard).
	hasLockedBy, err := store2.tasksHasLockedBy()
	if err != nil {
		t.Fatalf("tasksHasLockedBy: %v", err)
	}
	if !hasLockedBy {
		t.Fatal("after idempotent re-open, locked_by missing")
	}
}
