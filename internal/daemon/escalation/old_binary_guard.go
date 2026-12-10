package escalation

import (
	"context"
	"database/sql"

	"wefthq.dev/weft/internal/sqliteguard"
)

// Old names remain legacy-incompatible diagnostic views. A rename alone would allow
// an unversioned initializer to recreate writable tables beside the real data.
// A projection alone is skipped by count(*). The predicate forces evaluation
// during row access; an invalid JSON path includes the upgrade instruction in
// SQLite's runtime error, unlike json(invalidText)'s generic malformed-JSON error.
const oldNameReadError = `json_extract('{}','upgrade required: use current binary')`
const oldNameGuardRows = `(SELECT ` + oldNameReadError + ` AS upgrade_required FROM (SELECT 1) WHERE ` + oldNameReadError + ` IS NOT NULL)`

// Historical columns also evaluate the error, so filters on those columns cannot
// fold a constant NULL projection into an apparently authoritative empty result.
const oldInboxGuard = `CREATE VIEW escalations AS SELECT
 upgrade_required AS id, upgrade_required AS task_id, upgrade_required AS question,
 upgrade_required AS options_json, upgrade_required AS metadata_json,
 upgrade_required AS created_at, upgrade_required AS resolved_at,
 upgrade_required AS answer, upgrade_required AS resolved_by,
 upgrade_required AS executor_name, upgrade_required AS context_summary,
 upgrade_required AS worktree_path, upgrade_required AS store_requires_current_binary
 FROM ` + oldNameGuardRows
const oldMetaGuard = `CREATE VIEW _escalation_meta AS SELECT
 upgrade_required AS key, upgrade_required AS value,
 upgrade_required AS store_requires_current_binary FROM ` + oldNameGuardRows

// Only these exact earlier unshipped declarations may be replaced during replay.
const previousInboxGuard = `CREATE VIEW escalations AS SELECT 'store requires current binary' AS store_requires_current_binary`
const previousMetaGuard = `CREATE VIEW _escalation_meta AS SELECT 'store requires current binary' AS store_requires_current_binary`

func schemaObjectType(ctx context.Context, c *sql.Conn, name string) (string, error) {
	var kind string
	err := c.QueryRowContext(ctx, `SELECT type FROM sqlite_master WHERE name=? AND type IN ('table','view')`, name).Scan(&kind)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return kind, err
}

// This is part of the initial owner migration, including replay of its original
// unshipped layout. The writer reservation covers renames and both guard views.
func renameInboxTables(ctx context.Context, c *sql.Conn) error {
	for _, names := range [][2]string{{"escalations", "decision_inbox"}, {"_escalation_meta", "_decision_inbox_meta"}} {
		old, err := schemaObjectType(ctx, c, names[0])
		if err != nil {
			return err
		}
		next, err := schemaObjectType(ctx, c, names[1])
		if err != nil {
			return err
		}
		if old != "table" {
			continue
		}
		if next != "" {
			return &sqliteguard.SchemaError{Object: names[1]}
		}
		if names[0] == "escalations" {
			for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
				var table string
				name := "escalation_maintenance_" + op
				e := c.QueryRowContext(ctx, `SELECT tbl_name FROM sqlite_master WHERE type='trigger' AND name=?`, name).Scan(&table)
				if e != nil && e != sql.ErrNoRows {
					return e
				}
				if e == nil && table != "escalations" {
					return &sqliteguard.SchemaError{Object: name}
				}
				if _, err = c.ExecContext(ctx, `DROP TRIGGER IF EXISTS escalation_maintenance_`+op); err != nil {
					return err
				}
			}
		}
		if _, err = c.ExecContext(ctx, `ALTER TABLE `+names[0]+` RENAME TO `+names[1]); err != nil {
			return err
		}
	}
	for _, name := range []string{"idx_escalations_task", "idx_escalations_pending"} {
		var table string
		err := c.QueryRowContext(ctx, `SELECT tbl_name FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&table)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if table != "decision_inbox" {
			return &sqliteguard.SchemaError{Object: name}
		}
		if _, err = c.ExecContext(ctx, `DROP INDEX `+name); err != nil {
			return err
		}
	}
	return nil
}
func installOldNameGuards(ctx context.Context, c *sql.Conn) error {
	for _, guard := range []struct{ name, current, previous string }{
		{"escalations", oldInboxGuard, previousInboxGuard},
		{"_escalation_meta", oldMetaGuard, previousMetaGuard},
	} {
		kind, err := schemaObjectType(ctx, c, guard.name)
		if err != nil {
			return err
		}
		if kind != "" && kind != "view" {
			return &sqliteguard.SchemaError{Object: guard.name}
		}
		if kind == "view" {
			currentErr := sqliteguard.EnsureDefinition(ctx, c, guard.current, false)
			if currentErr == nil {
				continue
			}
			if err = sqliteguard.EnsureDefinition(ctx, c, guard.previous, false); err != nil {
				return currentErr
			}
			if _, err = c.ExecContext(ctx, `DROP VIEW `+guard.name); err != nil {
				return err
			}
		}
		if err = sqliteguard.EnsureDefinition(ctx, c, guard.current, true); err != nil {
			return err
		}
	}
	return nil
}

func verifyInboxGuards(ctx context.Context, db *sql.DB) error {
	for _, name := range []string{"decision_inbox", "_decision_inbox_meta"} {
		var kind string
		if err := db.QueryRowContext(ctx, `SELECT type FROM sqlite_master WHERE name=?`, name).Scan(&kind); err != nil {
			return err
		}
		if kind != "table" {
			return &sqliteguard.SchemaError{Object: name}
		}
	}
	for _, ddl := range []string{oldInboxGuard, oldMetaGuard} {
		if err := sqliteguard.EnsureDefinition(ctx, db, ddl, false); err != nil {
			return err
		}
	}
	return nil
}
