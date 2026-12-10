package sqlite

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"wefthq.dev/weft/internal/sqliteguard"
)

type decisionMigrationFence struct{ name, definition string }

// Installation and ledger dependency accounting share the complete declarations.
func decisionMigrationFences(table string) [3]decisionMigrationFence {
	quoted := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
	prefix := `decision_maintenance_` + fmt.Sprintf("%x", sha256.Sum256([]byte(table))) + `_`
	var fences [3]decisionMigrationFence
	for i, op := range []string{"INSERT", "UPDATE", "DELETE"} {
		name := prefix + strings.ToLower(op)
		fences[i] = decisionMigrationFence{name: name, definition: `CREATE TRIGGER ` + name + ` BEFORE ` + op + ` ON ` + quoted + `
 WHEN NOT EXISTS(SELECT 1 FROM decision_migration_control WHERE ` + sqliteguard.LegacyPredicate + `)
 BEGIN SELECT RAISE(ABORT,'decision_migration_blocked'); END`}
	}
	return fences
}

// decisionMigrationLedgerDependencies inventories exactly the fences attached to
// the shared ledgers. SQLite drops these self-attached triggers with the rebuilt
// tables; the current owner reinstalls them before the migration commits.
func decisionMigrationLedgerDependencies() []decisionMigrationFence {
	var dependencies []decisionMigrationFence
	for _, table := range []string{"dispatch_lifecycle_handles", "dispatch_lifecycle_receipts"} {
		fences := decisionMigrationFences(table)
		dependencies = append(dependencies, fences[:]...)
	}
	return dependencies
}
