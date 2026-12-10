package quest

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strconv"

	"wefthq.dev/weft/core/timefmt"
)

type timestampColumn struct {
	table  string
	column string
}

var timestampColumns = []timestampColumn{
	{"quests", "created_at"},
	{"quests", "updated_at"},
	{"quests", "stowed_at"},
	{"quests", "archived_at"},
	{"quests", "completed_at"},
	{"strands", "created_at"},
	{"strands", "updated_at"},
	{"strands", "completed_at"},
	{"strands", "archived_at"},
	{"quest_journal", "created_at"},
}

// migrateSchema advances quest.db to SchemaVersion. The version-2 migration
// losslessly re-spells historical variable-precision RFC3339Nano timestamps
// into the canonical fixed-width UTC nanosecond form. The version-3 migration
// rewrites legacy empty-string parent_quest_id values to SQL NULL, so a cleared
// parent is a real absence of a reference rather than an FK-shaped empty
// string that foreign_keys=ON refuses when a quest has no matching id. All
// updates and the version stamp commit atomically, and the schema-version gate
// makes each normalization idempotent (a second pass changes zero rows). This
// mirrors weft-local's v40->v41 migration.
func migrateSchema(ctx context.Context, db *sql.DB) error {
	var versionValue string
	if err := db.QueryRowContext(ctx,
		`SELECT value FROM _quest_meta WHERE key = 'schema_version'`,
	).Scan(&versionValue); err != nil {
		return fmt.Errorf("reading quest schema version: %w", err)
	}
	version, err := strconv.Atoi(versionValue)
	if err != nil {
		return fmt.Errorf("parsing quest schema version %q: %w", versionValue, err)
	}
	if version >= SchemaVersion {
		return nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning quest schema migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var totalSkipped int
	if version < 2 {
		for _, target := range timestampColumns {
			skipped, err := normalizeQuestTimestampColumn(ctx, tx, target.table, target.column)
			if err != nil {
				return fmt.Errorf("normalizing %s.%s: %w", target.table, target.column, err)
			}
			totalSkipped += skipped
		}
	}

	if version < 3 {
		// Idempotent by construction (the WHERE clause matches only ''), and
		// gated so it runs once per legacy database rather than on every open.
		if _, err := tx.ExecContext(ctx,
			`UPDATE quests SET parent_quest_id = NULL WHERE parent_quest_id = ''`,
		); err != nil {
			return fmt.Errorf("normalizing empty quest parent ids: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE _quest_meta SET value = ? WHERE key = 'schema_version'`,
		fmt.Sprintf("%d", SchemaVersion),
	); err != nil {
		return fmt.Errorf("stamping quest schema version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing quest schema migration: %w", err)
	}

	if totalSkipped > 0 {
		slog.Warn("quest timestamp normalization skipped unparseable values",
			"skipped_rows", totalSkipped)
	}
	return nil
}

// normalizeQuestTimestampColumn rewrites one compile-time-selected timestamp
// column and returns the number of unparseable values left unchanged.
func normalizeQuestTimestampColumn(
	ctx context.Context,
	tx *sql.Tx,
	table, column string,
) (skipped int, err error) {
	// The table and column identifiers come only from timestampColumns'
	// compile-time literal set, never user input.
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(
		`SELECT rowid, %s FROM %s WHERE %s IS NOT NULL AND %s != ''`,
		column, table, column, column,
	))
	if err != nil {
		return 0, fmt.Errorf("selecting rows: %w", err)
	}

	type pendingUpdate struct {
		rowid int64
		value string
	}
	var updates []pendingUpdate

	for rows.Next() {
		var (
			rowid int64
			value string
		)
		if err := rows.Scan(&rowid, &value); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scanning row: %w", err)
		}
		parsed, err := timefmt.Parse(value)
		if err != nil {
			slog.Warn("leaving unparseable quest timestamp unchanged",
				"table", table, "column", column, "rowid", rowid,
				"value", value, "error", err)
			skipped++
			continue
		}
		fixed := timefmt.Format(parsed)
		if fixed != value {
			updates = append(updates, pendingUpdate{rowid: rowid, value: fixed})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterating rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("closing rows: %w", err)
	}

	if len(updates) == 0 {
		return skipped, nil
	}

	stmt, err := tx.PrepareContext(ctx, fmt.Sprintf(
		`UPDATE %s SET %s = ? WHERE rowid = ?`, table, column,
	))
	if err != nil {
		return 0, fmt.Errorf("preparing update: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	for _, update := range updates {
		if _, err := stmt.ExecContext(ctx, update.value, update.rowid); err != nil {
			return 0, fmt.Errorf("updating rowid %d: %w", update.rowid, err)
		}
	}
	return skipped, nil
}
