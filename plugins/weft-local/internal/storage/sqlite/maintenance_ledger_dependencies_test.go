package sqlite

import (
	"database/sql"
	"strings"
	"testing"
)

func maintenanceLedgerReferenceQuery(inventory []decisionMigrationFence) (string, []any) {
	managed := `SELECT NULL,NULL WHERE 0`
	var args []any
	for _, dependency := range inventory {
		managed += ` UNION ALL SELECT ?,?`
		args = append(args, dependency.name, dependency.definition)
	}
	return `
WITH managed(name,definition) AS (` + managed + `), targets(name) AS (
 VALUES ('dispatch_lifecycle_handles'), ('dispatch_lifecycle_receipts')
)
SELECT printf('%s %s references %s', m.type, m.name, target.name)
 FROM sqlite_master m JOIN targets target ON instr(lower(m.sql), target.name)>0
 WHERE m.type IN ('trigger','view')
   AND NOT (m.type='trigger' AND m.name='dispatch_task_delete_guard')
   AND NOT (m.type='trigger' AND EXISTS(SELECT 1 FROM managed d WHERE d.name=m.name AND d.definition=m.sql))
UNION ALL
SELECT printf('foreign key %s[%d] references %s', m.name, f.id, f."table")
 FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
 JOIN targets target ON lower(f."table")=target.name
 WHERE m.type='table'
UNION ALL
SELECT printf('registered ledger dependency %s is missing or has a different definition', d.name)
 FROM managed d LEFT JOIN sqlite_master m ON m.name=d.name AND m.type='trigger'
 WHERE m.sql IS NULL OR m.sql<>d.definition
ORDER BY 1`, args
}

func maintenanceLedgerReferences(t *testing.T, db *sql.DB, inventory []decisionMigrationFence) []string {
	t.Helper()
	query, args := maintenanceLedgerReferenceQuery(inventory)
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var references []string
	for rows.Next() {
		var reference string
		if err := rows.Scan(&reference); err != nil {
			t.Fatal(err)
		}
		references = append(references, reference)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return references
}

func TestMaintenanceLedgerDependencyGuardControls(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		s := newTestStore(t)
		if got := maintenanceLedgerReferences(t, s.DB(), decisionMigrationLedgerDependencies()); len(got) != 0 {
			t.Fatal("installed dependencies not accounted for", got)
		}
	})
	t.Run("unregistered", func(t *testing.T) {
		s := newTestStore(t)
		if _, err := s.DB().Exec(`CREATE TRIGGER extra_ledger_reference BEFORE UPDATE ON tasks BEGIN SELECT count(*) FROM dispatch_lifecycle_handles; END`); err != nil {
			t.Fatal(err)
		}
		got := maintenanceLedgerReferences(t, s.DB(), decisionMigrationLedgerDependencies())
		if len(got) != 1 || !strings.Contains(got[0], "extra_ledger_reference") {
			t.Fatal("unregistered dependency escaped or unrelated dependencies leaked", got)
		}
	})
	t.Run("mismatched", func(t *testing.T) {
		s := newTestStore(t)
		dependency := decisionMigrationLedgerDependencies()[0]
		if _, err := s.DB().Exec(`DROP TRIGGER ` + dependency.name + `;CREATE TRIGGER ` + dependency.name + ` BEFORE INSERT ON tasks BEGIN SELECT 1; END`); err != nil {
			t.Fatal(err)
		}
		got := maintenanceLedgerReferences(t, s.DB(), decisionMigrationLedgerDependencies())
		if len(got) != 1 || !strings.Contains(got[0], dependency.name) {
			t.Fatal("registered name hid a mismatched definition", got)
		}
	})
	t.Run("missing_inventory_entry", func(t *testing.T) {
		s := newTestStore(t)
		inventory := decisionMigrationLedgerDependencies()
		got := maintenanceLedgerReferences(t, s.DB(), inventory[1:])
		if len(got) != 1 || !strings.Contains(got[0], inventory[0].name) {
			t.Fatal("missing inventory entry was not detected", got)
		}
	})
}
