package sqlite

// schema_migrations_v39_v40.go holds the migration helper that supports the
// v39->v40 migration -- dropping weft-local's interactive quest ownership.
//
// Quest (interactive cognitive-focus tracking) moved to host CORE with its own
// dedicated .weft/quest.db (internal/quest), modeled on internal/daemon/
// escalation's .weft/daemon.db, as part of the "storage bounded contexts"
// release. weft-local no longer declares/serves the `quest` tool and its fresh
// schema (schema.go) no longer materializes the quests/strands/quest_journal
// tables. This migration drops those three tables from any pre-existing
// weft-local database (hard cutover; core owns the data via the one-shot
// `weft quest-migrate` cutover). work_sessions is a DISTINCT table (daemon/work
// provenance) and is NOT touched here. Split out of schema.go to keep that file
// under the per-file line cap; mirrors the schema_migrations_v38_v39 convention.

import (
	"database/sql"
	"fmt"
)

// migrateV39ToV40 drops the interactive quest tables (quest_journal, strands,
// quests) from an existing weft-local database. Quest ownership moved to core
// (.weft/quest.db); weft-local's fresh schema no longer creates these tables.
//
// Dropped in child->parent order (quest_journal and strands reference quests;
// strands self-reference) for defensiveness even though migrateSchema runs the
// migration transaction under PRAGMA foreign_keys=OFF, so a parent DROP would
// not cascade to children mid-migration.
//
// Idempotent: DROP TABLE IF EXISTS is safe for fresh-schema fixtures (tables
// already absent), stamp-downgrade tests, and partially-prepared databases that
// carry only some of the three tables but still need their schema_version walked
// forward.
func migrateV39ToV40(tx *sql.Tx) error {
	for _, table := range []string{"quest_journal", "strands", "quests"} {
		if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + table); err != nil {
			return fmt.Errorf("migrating v39->v40 (drop %s): %w", table, err)
		}
	}
	return nil
}
