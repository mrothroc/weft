package sqlite

import (
	"strings"
	"testing"
)

// TestMigrateV34ToV35_PreservesEveryReviewResultColumn guards the
// INSERT...SELECT copy that migrateV34ToV35 performs while rebuilding
// `review_results` to widen the verdict CHECK to include 'escalate'. The
// pre-existing test for this migration
// (schema_migrations_v34_v35_test.go) asserted only that the verdict and
// findings_json values came through; every other column of the nine was
// unguarded, so a column dropped from the copy SQL would have been silently
// refilled from its DEFAULT.
//
// The expected column set is the INDEPENDENT pre-rebuild v34 shape
// (reviewResultsV34DDL — see that const for its exact provenance and for why
// its verdict CHECK is the pre-acde58aa three-term whitelist), not anything
// read out of the migration's own DDL. The same end-to-end probes as the
// v23->v24 guard apply: the fixture is
// confirmed to be the pre-widening shape (its DDL has no 'escalate', which is
// also what makes the migration's idempotency probe take the rebuild path),
// the migration is confirmed to have run, and then every column tuple and every
// column value is asserted to have survived.
func TestMigrateV34ToV35_PreservesEveryReviewResultColumn(t *testing.T) {
	s := openGuardStore(t)

	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling foreign keys: %v", err)
	}
	// Demote the live review_results table to the v34 fresh shape, whose verdict
	// CHECK predates 'escalate'.
	if _, err := s.db.Exec(`DROP TABLE review_results`); err != nil {
		t.Fatalf("dropping live review_results: %v", err)
	}
	if _, err := s.db.Exec(reviewResultsV34DDL); err != nil {
		t.Fatalf("creating v34 source review_results table: %v", err)
	}

	fixtureCols := pragmaTableColumns(t, s.db, "review_results")
	if len(fixtureCols) != 9 {
		t.Fatalf("v34 fixture has %d columns, want 9: %v", len(fixtureCols), columnNames(fixtureCols))
	}
	var fixtureDDL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&fixtureDDL); err != nil {
		t.Fatalf("reading v34 fixture DDL: %v", err)
	}
	if strings.Contains(fixtureDDL, "'escalate'") {
		t.Fatalf("v34 fixture already carries the widened verdict CHECK; migrateV34ToV35 would no-op and the guard would be vacuous:\n%s", fixtureDDL)
	}

	vals := sentinelValuesFor(fixtureCols, reviewResultsSentinelSpec)
	assertSentinelCoverage(t, fixtureCols, vals)
	seedSentinelRow(t, s.db, "review_results", reviewResultsSentinelSpec)

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := migrateV34ToV35(tx); err != nil {
		t.Fatalf("migrateV34ToV35: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var afterDDL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&afterDDL); err != nil {
		t.Fatalf("reading rebuilt review_results DDL: %v", err)
	}
	if !strings.Contains(afterDDL, "'escalate'") {
		t.Fatalf("rebuild did not widen the verdict CHECK to 'escalate'; this test would pass vacuously:\n%s", afterDDL)
	}

	postCols := pragmaTableColumns(t, s.db, "review_results")
	assertColumnTuplesMatch(t, "v34->v35 rebuilt review_results", fixtureCols, postCols)
	assertEveryColumnPreserved(t, "v34->v35 copy", s.db, "review_results", fixtureCols, vals)
}
