package sqlite

// schema_migrations_v34_v35.go holds the v34->v35 migration step. Split out
// of schema.go to keep that file under the per-file line limit; the
// migrationSteps registration in schema.go references this function.
//
// SchemaVersion ordering:
//   - v31->v32 and v32->v33 are reserved for the host-originated
//     work-session migrations.
//   - v33->v34 runs the post-tx tasks lifecycle rebuild.
//   - v34->v35 is THIS task's verdict='escalate' CHECK widen for the
//     review_results table, shifted from the old plugin v32->v33 slot.

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// migrateV34ToV35 widens the review_results.verdict CHECK constraint to
// include 'escalate', bringing the plugin-internal sqlite store into
// parity with the host's verdict whitelist (see
// internal/storage/sqlite/schema.go review_results table).
//
// An earlier change found that the plugin's mirror was rejecting
// model.ReviewVerdictEscalate writes at the SQLite CHECK level, breaking
// any code path that drove the plugin-internal store with an escalated
// verdict (notably the release_shipped gate's Q4 staleness signal when
// wired against the plugin-internal store). SQLite does not support
// ALTER CONSTRAINT, so the table must be rebuilt — same pattern as
// migrateV23ToV24 for the tasks-table 'escalated' status widen.
//
// Strictly additive: the new CHECK whitelist is
// ('approved','needs_revision','escalate','rejected') — every pre-existing
// row with one of the original three verdicts passes the new CHECK by
// definition, so no row needs translation.
//
// Idempotent: probes the existing DDL for the 'escalate' literal and
// skips the rebuild when the widened CHECK is already in place. This
// matches the v25->v26 / v26->v27 / v28->v29 idempotency pattern so
// re-runs against an already-migrated DB (or a fresh DB stamped at
// SchemaVersion that happens to invoke the migration step) are no-ops.
func migrateV34ToV35(tx *sql.Tx) error {
	var ddl string
	err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		// Table does not exist on this DB (e.g. a minimal-shape test
		// fixture that stamps an upgrade-source DB without seeding every
		// table). When the table is absent there is nothing to widen —
		// the fresh-schema DDL creates review_results with the widened
		// CHECK already in place at first opening. No-op here.
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrating v34->v35 (read review_results DDL): %w", err)
	}
	// Already widened — nothing to do.
	if strings.Contains(ddl, "'escalate'") {
		return nil
	}

	// Build a new table with the widened CHECK under a temp name, copy rows
	// across (release_id + source_sha columns were added by v28->v29 so
	// they're present on every v34 DB; preserve them verbatim), drop the old
	// table, then RENAME THE NEW TABLE INTO PLACE, recreate indexes. Renaming
	// the new table into place (rather than renaming review_results away first)
	// matches the canonical migrateTasksLifecycleConstraints and avoids the
	// legacy_alter_table=OFF FK-clause rewrite hazard (see migrateV23ToV24
	// doc comment). FK enforcement is disabled for the whole migration by
	// migrateSchema.
	if _, err := tx.Exec(`CREATE TABLE _review_results_v35_rebuild (
		id            TEXT PRIMARY KEY,
		task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		release_id    TEXT,
		review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
		verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected')),
		findings_json TEXT NOT NULL DEFAULT '[]',
		source_sha    TEXT NOT NULL DEFAULT '',
		reviewed_at   TEXT NOT NULL,
		created_at    TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrating v34->v35 (create review_results rebuild with widened verdict CHECK): %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO _review_results_v35_rebuild (
		id, task_id, release_id, review_type, verdict, findings_json,
		source_sha, reviewed_at, created_at
	)
	SELECT
		id, task_id, release_id, review_type, verdict, findings_json,
		source_sha, reviewed_at, created_at
	FROM review_results`); err != nil {
		return fmt.Errorf("migrating v34->v35 (copy review_results rows): %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE review_results`); err != nil {
		return fmt.Errorf("migrating v34->v35 (drop old review_results): %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE _review_results_v35_rebuild RENAME TO review_results`); err != nil {
		return fmt.Errorf("migrating v34->v35 (rename rebuild into place): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_review_results_task ON review_results(task_id)`); err != nil {
		return fmt.Errorf("migrating v34->v35 (idx_review_results_task): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_review_results_release
		ON review_results(release_id, review_type, created_at)`); err != nil {
		return fmt.Errorf("migrating v34->v35 (idx_review_results_release): %w", err)
	}
	return nil
}
