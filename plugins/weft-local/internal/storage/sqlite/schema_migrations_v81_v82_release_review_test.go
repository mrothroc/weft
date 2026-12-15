package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// releasedReleaseReviewFixture builds a store at the schema head immediately
// before this step (v81: the human-decision step) by walking the migration
// registry over the released v71 fixture. It is derived from schema.go's git
// history, never from the new DDL.
func releasedReleaseReviewFixture(t *testing.T, path string) {
	t.Helper()
	db := releasedProcessSchema71(t, path)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range migrationSteps {
		if step.from < 71 || step.to >= releaseReviewSchemaVersion {
			continue
		}
		if err := step.exec(tx); err != nil {
			t.Fatalf("migrate released fixture %d->%d: %v", step.from, step.to, err)
		}
	}
	if _, err := tx.Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, releaseReviewSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func tableNames(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_schema WHERE type='table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	names := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestReleaseReviewMigrationUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "release-review.db")
	releasedReleaseReviewFixture(t, path)

	beforeDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	before := tableNames(t, beforeDB)
	// The predecessor fixture is the v81 schema defined by the human-decision
	// step; its table must already exist before this step runs.
	if !before["human_decision_requests"] {
		t.Fatal("predecessor fixture is missing human_decision_requests")
	}
	seedSentinelRow(t, beforeDB, "review_results", reviewResultsSentinelSpec)
	seededCols := pragmaTableColumns(t, beforeDB, "review_results")
	if err := beforeDB.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := New(path, root, false)
	if err != nil {
		t.Fatalf("upgrade through production opener: %v", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })

	var version int
	if err := upgraded.db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != SchemaVersion || RegisteredSchemaVersion() != version {
		t.Fatalf("upgrade schema version=%d registered=%d err=%v, want %d", version, RegisteredSchemaVersion(), err, SchemaVersion)
	}

	// Every pre-existing table survives.
	after := tableNames(t, upgraded.db)
	for name := range before {
		if !after[name] {
			t.Errorf("pre-existing table %s disappeared", name)
		}
	}
	for _, name := range []string{"release_review_attempts", "release_review_decisions", "human_decision_requests"} {
		if !after[name] {
			t.Fatalf("new or predecessor table %s is missing", name)
		}
	}

	// The seeded review_results row and every column survive, checked from
	// PRAGMA-derived columns rather than a hand-written list.
	seedCheckDB := upgraded.db
	cols := pragmaTableColumns(t, seedCheckDB, "review_results")
	assertColumnTuplesMatch(t, "review_results upgraded vs seeded", seededCols, cols)
	if len(cols) == 0 {
		t.Fatal("review_results has no columns")
	}
	var rows int
	if err := seedCheckDB.QueryRow("SELECT count(*) FROM review_results").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("review_results rows=%d err=%v, want 1", rows, err)
	}

	// The new tables match the fresh schema DDL exactly.
	fresh := newTestStore(t)
	for _, table := range []struct{ name, want string }{
		{"release_review_attempts", currentReleaseReviewAttemptsTableDDL()},
		{"release_review_decisions", releaseReviewDecisionsTableDDL},
	} {
		var upgradeDDL, freshDDL string
		query := "SELECT sql FROM sqlite_schema WHERE type='table' AND name=?"
		if err := upgraded.db.QueryRow(query, table.name).Scan(&upgradeDDL); err != nil {
			t.Fatalf("upgraded %s: %v", table.name, err)
		}
		if err := fresh.db.QueryRow(query, table.name).Scan(&freshDDL); err != nil {
			t.Fatalf("fresh %s: %v", table.name, err)
		}
		if normalizedDispatchDDL(upgradeDDL) != normalizedDispatchDDL(freshDDL) {
			t.Errorf("fresh %s differs from upgrade:\nfresh: %s\nupgrade: %s", table.name, freshDDL, upgradeDDL)
		}
		if normalizedDispatchDDL(upgradeDDL) != normalizedDispatchDDL(table.want) {
			t.Errorf("upgraded %s DDL does not match the declared shape:\n%s", table.name, upgradeDDL)
		}
	}

	// The named indexes exist.
	for _, index := range []string{"idx_release_review_attempts_slot", "idx_release_review_attempts_input", "idx_release_review_decisions_release"} {
		var n int
		if err := upgraded.db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='index' AND name=?", index).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s present=%d err=%v, want 1", index, n, err)
		}
	}

	// The live attempt table accepts a canonical row and rejects a bad state.
	if _, err := upgraded.db.Exec(`INSERT INTO release_review_attempts(attempt_id,project_id,release_id,slot,owner_plugin_id,owner_source,owner_component,state,created_at,updated_at) VALUES('a','p','r','static','weft-local','bundled','gates','admitted','stamp','stamp')`); err != nil {
		t.Fatalf("valid attempt insert: %v", err)
	}
	if _, err := upgraded.db.Exec(`INSERT INTO release_review_attempts(attempt_id,project_id,release_id,slot,owner_plugin_id,owner_source,owner_component,state,created_at,updated_at) VALUES('b','p','r','static','weft-local','bundled','gates','invented','stamp','stamp')`); err == nil {
		t.Error("invalid attempt state accepted")
	}
}

func TestReleaseReviewMigrationRefusesDivergentShape(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "divergent.db")
	releasedReleaseReviewFixture(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE release_review_attempts (attempt_id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := New(path, root, false); err == nil {
		t.Fatal("divergent release_review_attempts shape was accepted")
	}
}
