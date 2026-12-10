package sqlite

// schema_migrations_v43_v44.go removes the work-session primer-reference and
// waiver tables together. Their only consumer enforced after-the-fact primer
// ordering, and their write methods had no reachable production API. Keeping
// either table would preserve a storage contract for evidence the product no
// longer accepts or evaluates.
//
// Existing child rows are deliberately discarded: they cannot affect the
// replacement authorship-continuity policy, and retaining inaccessible audit
// rows would imply the retired policy remained meaningful. Work-session parent
// rows survive unchanged. DROP TABLE IF EXISTS makes replay idempotent and also
// supports minimal historical fixtures that never created the child tables.

import (
	"database/sql"
	"fmt"
)

func migrateV43ToV44(tx *sql.Tx) error {
	for _, table := range []string{"work_session_primer_refs", "work_session_waivers"} {
		if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + table); err != nil {
			return fmt.Errorf("migrating v43->v44 (drop %s): %w", table, err)
		}
	}
	return nil
}
