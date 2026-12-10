package storeinit

import (
	"database/sql"
	"reflect"
	"testing"
)

func TestOpenSQLite_DesignOperatorOverrideMigration(t *testing.T) {
	root, path, historical := historicalAttestationFixture(t)
	seedHistoricalApproval(t, historical, "manual", "ready_for_implementation", "approved", "", false)
	seedHistoricalApproval(t, historical, "reviewed", "ready_for_implementation", "approved", "", true)
	query := "SELECT id,status,reviewed_at FROM designs ORDER BY id"
	before := reviewMigrationRows(t, historical, query)
	if err := historical.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	db := store.(interface{ DB() *sql.DB }).DB()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM design_operator_overrides").Scan(&count); err != nil || count != 0 {
		t.Fatalf("override audit table must exist with no inferred receipts: count=%d (%v)", count, err)
	}
	if after := reviewMigrationRows(t, db, query); !reflect.DeepEqual(before, after) {
		t.Fatalf("migration rewrote historical designs: %v -> %v", before, after)
	}
	if err := db.QueryRow("SELECT count(*) FROM design_approval_grandfathers").Scan(&count); err != nil || count != 1 {
		t.Fatalf("existing legacy enrollment changed: count=%d (%v)", count, err)
	}
}
