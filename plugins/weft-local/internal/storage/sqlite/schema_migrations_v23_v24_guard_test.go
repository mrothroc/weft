package sqlite

import (
	"strings"
	"testing"
)

// TestMigrateV23ToV24_PreservesEveryTaskColumn guards the INSERT...SELECT copy
// that migrateV23ToV24 performs while rebuilding `tasks` to widen the status
// CHECK to include 'escalated'. Before this test the copy was unguarded: a
// column dropped from the copy SQL would have been silently refilled from its
// DEFAULT and no test in this package noticed.
//
// The expected column set is the INDEPENDENT v23 shape (tasksV23DDL, from
// commit c1c151fa — see that const for the provenance), not anything read out
// of the migration's own DDL. That distinction is the whole point: a column
// missing from both the rebuild DDL and the copy SQL is invisible to a check
// that derives its expectations from the rebuild.
//
// The migration is driven through the real function, not through a test-side
// copy of its SQL, because the SQL is inlined in tx.Exec and cannot be parsed
// from a test. What is asserted end to end:
//
//  1. the pre-rebuild fixture is genuinely the 16-column v23 shape (a fixture
//     that had drifted forward would make the test vacuous);
//  2. the migration is not a no-op (the widened CHECK literal is present after);
//  3. every post-migration column tuple equals the fixture's — a column dropped
//     from the rebuild DDL, or renamed, or re-typed, fails here by name;
//  4. every column's seeded value survives the copy — a column dropped from the
//     copy SQL only fails here, because SQLite refills it from its DEFAULT.
func TestMigrateV23ToV24_PreservesEveryTaskColumn(t *testing.T) {
	s := openGuardStore(t)

	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling foreign keys: %v", err)
	}
	// Demote the live tasks table to the v23 shape, so the migration has the
	// pre-rebuild source it was written for.
	if _, err := s.db.Exec(`DROP TABLE tasks`); err != nil {
		t.Fatalf("dropping live tasks: %v", err)
	}
	if _, err := s.db.Exec(tasksV23DDL); err != nil {
		t.Fatalf("creating v23 source tasks table: %v", err)
	}

	fixtureCols := pragmaTableColumns(t, s.db, "tasks")
	if len(fixtureCols) != 16 {
		t.Fatalf("v23 fixture has %d columns, want 16: %v", len(fixtureCols), columnNames(fixtureCols))
	}
	for _, absent := range []string{"locked_by", "estimated_hours"} {
		if columnNameSet(fixtureCols)[absent] {
			t.Fatalf("v23 fixture unexpectedly declares %s; it did not exist at plugin schema v23", absent)
		}
	}

	vals := sentinelValuesFor(fixtureCols, tasksSentinelSpec)
	assertSentinelCoverage(t, fixtureCols, vals)
	seedSentinelRow(t, s.db, "tasks", tasksSentinelSpec)

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := migrateV23ToV24(tx); err != nil {
		t.Fatalf("migrateV23ToV24: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var afterDDL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&afterDDL); err != nil {
		t.Fatalf("reading rebuilt tasks DDL: %v", err)
	}
	if !strings.Contains(afterDDL, "'escalated'") {
		t.Fatalf("rebuild did not widen the status CHECK to 'escalated'; this test would pass vacuously:\n%s", afterDDL)
	}

	postCols := pragmaTableColumns(t, s.db, "tasks")
	assertColumnTuplesMatch(t, "v23->v24 rebuilt tasks", fixtureCols, postCols)
	assertEveryColumnPreserved(t, "v23->v24 copy", s.db, "tasks", fixtureCols, vals)
}
