package sqlite

import "testing"

// RENAME rewrites live references even with FK enforcement disabled. Any new
// inbound reference must be handled explicitly by the ledger rebuild first.
func TestDispatchLedgerRebuildReferences(t *testing.T) {
	s := newTestStore(t)
	query, args := maintenanceLedgerReferenceQuery(decisionMigrationLedgerDependencies())
	rows, err := s.db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	for rows.Next() {
		var reference string
		if err := rows.Scan(&reference); err != nil {
			t.Fatal(err)
		}
		t.Errorf("unmanaged ledger rebuild dependency: %s", reference)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
