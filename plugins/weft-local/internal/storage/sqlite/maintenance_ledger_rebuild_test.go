package sqlite

import (
	"database/sql"
	"strings"
	"testing"
)

func assertMaintenanceLedgerFences(t *testing.T, db *sql.DB) {
	t.Helper()
	inventory := decisionMigrationLedgerDependencies()
	if len(inventory) != 6 {
		t.Fatalf("ledger inventory has %d objects, want six", len(inventory))
	}
	for _, dependency := range inventory {
		var actual string
		if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`, dependency.name).Scan(&actual); err != nil {
			t.Fatal(dependency.name, err)
		}
		if actual != dependency.definition {
			t.Fatalf("ledger fence definition changed: %s", dependency.name)
		}
	}
}

func TestMaintenanceLedgerFencesHistoricalUpgrade(t *testing.T) {
	path, root := openFrozenSessionFixture(t, "schema_v61.sql")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	assertMaintenanceLedgerFences(t, s.DB())
	if got := maintenanceLedgerReferences(t, s.DB(), decisionMigrationLedgerDependencies()); len(got) != 0 {
		t.Fatal("upgrade left unmanaged ledger dependencies", got)
	}
}

func TestMaintenanceLedgerFenceRebuildTransaction(t *testing.T) {
	s := newTestStore(t)
	s.DB().SetMaxOpenConns(1)
	assertMaintenanceLedgerFences(t, s.DB())
	// The empty successor layout has no retained reservation history. Its
	// pre-dispatch replay deliberately drops the ledgers and their own triggers.
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = preparePreDispatchMigration(tx, 57); err != nil {
		t.Fatal(err)
	}
	for _, dependency := range decisionMigrationLedgerDependencies() {
		var present int
		if err = tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name=?`, dependency.name).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if present != 0 {
			t.Fatal("fixture did not reach the ledger-dropping replay", dependency.name)
		}
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertMaintenanceLedgerFences(t, s.DB())

	// This test-only TEMP trigger inspects the real migration transaction before
	// its version stamp and commit, not a separate repair on the next open.
	var predicates []string
	for _, dependency := range decisionMigrationLedgerDependencies() {
		predicates = append(predicates, `(name=`+quoteSQLString(dependency.name)+` AND sql=`+quoteSQLString(dependency.definition)+`)`)
	}
	check := `CREATE TEMP TRIGGER maintenance_ledger_commit_proof BEFORE UPDATE OF value ON main._weft_meta WHEN NEW.key='schema_version'
 BEGIN SELECT CASE WHEN (SELECT count(*) FROM main.sqlite_master WHERE type='trigger' AND (` + strings.Join(predicates, " OR ") + `))<>6
 THEN RAISE(ABORT,'ledger fences missing before version stamp') END; END`
	if _, err = s.DB().Exec(check); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`UPDATE _weft_meta SET value='57' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err = s.migrateSchema(57); err != nil {
		t.Fatal("migration replay", err)
	}
	assertMaintenanceLedgerFences(t, s.DB())
}

func TestMaintenanceLedgerFencesRestampedStore(t *testing.T) {
	for _, stamp := range []string{"57", "61", "62", "63", "67", "68", "69", "70", "71"} {
		t.Run(stamp, func(t *testing.T) {
			s := newTestStore(t)
			if _, err := s.DB().Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(s.dbPath, s.projectRoot, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := reopened.Close(); err != nil {
					t.Error(err)
				}
			}()
			assertMaintenanceLedgerFences(t, reopened.DB())
		})
	}
}
