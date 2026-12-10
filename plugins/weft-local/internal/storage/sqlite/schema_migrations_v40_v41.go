package sqlite

// schema_migrations_v40_v41.go normalizes existing timestamp strings to the
// canonical fixed-width nanosecond format (formatTime / core/timefmt.Format).
//
// Historically these columns were written with time.RFC3339Nano, which TRIMS
// trailing fractional zeros and omits the decimal point for whole-second
// instants — producing VARIABLE-WIDTH strings. Under lexical (string) ORDER BY
// a whole-second stamp ("...05Z") sorts AFTER a sub-second stamp in the same
// second ("...05.5Z") because '.' (0x2E) < 'Z' (0x5A). PR #931 added rowid
// tiebreaks as defense-in-depth, but the primary sort key stayed wrong for
// distinct instants. This migration re-spells every affected value to the fixed
// nine-digit-fraction form so byte order matches chronological order, and so
// OCC equality predicates (WHERE updated_at = ?) and lexical range filters keep
// matching the new fixed-width writers.
//
// The re-spelling is LOSSLESS: RFC3339Nano already carries nanosecond
// resolution, so parse-then-format-fixed preserves the exact instant and only
// changes string width. The migration is idempotent — an already-fixed value
// reformats to itself and is skipped.
//
// Excluded (audited, not the defect): task_queue (SQLite DATETIME), and
// gate_checkpoints / entity_store (written with fixed-width second-precision
// time.RFC3339 — no variable fractional part). See the v40->v41 design.

import (
	"database/sql"
	"fmt"
	"log/slog"
	"time"
)

// v41TimestampColumn names a single string-typed timestamp column that the
// v40->v41 migration normalizes to fixed-width nanosecond format.
type v41TimestampColumn struct {
	table  string
	column string
}

// v41TimestampColumns is the exhaustive set of RFC3339Nano TEXT timestamp
// columns written by this store. Keep it in sync with the fresh-DB DDL
// (schema.go / workSessionsSchemaDDL): every column formatted via formatTime /
// formatNullableTime on write belongs here so existing rows are normalized to
// match new writes. Nullable columns are handled uniformly — the SELECT filters
// out NULL/empty values.
var v41TimestampColumns = []v41TimestampColumn{
	{"interchange_imports", "created_at"},
	{"projects", "created_at"},
	{"projects", "updated_at"},
	{"releases", "reviewed_at"},
	{"releases", "created_at"},
	{"releases", "updated_at"},
	{"epics", "due_date"},
	{"epics", "created_at"},
	{"epics", "updated_at"},
	{"user_journeys", "due_date"},
	{"user_journeys", "created_at"},
	{"user_journeys", "updated_at"},
	{"tasks", "claimed_at"},
	{"tasks", "created_at"},
	{"tasks", "updated_at"},
	{"tasks", "completed_at"},
	{"task_progress", "logged_at"},
	{"task_status_log", "changed_at"},
	{"agents", "last_seen"},
	{"agents", "created_at"},
	{"work_logs", "created_at"},
	{"designs", "reviewed_at"},
	{"designs", "created_at"},
	{"designs", "updated_at"},
	{"task_dependencies", "created_at"},
	{"release_dependencies", "created_at"},
	{"review_results", "reviewed_at"},
	{"review_results", "created_at"},
	{"cost_records", "started_at"},
	{"cost_records", "completed_at"},
	{"decisions", "created_at"},
	{"decisions", "updated_at"},
	{"knowledge_relationships", "created_at"},
	{"knowledge_history", "changed_at"},
	{"work_sessions", "started_at"},
	{"work_sessions", "ended_at"},
	{"work_sessions", "created_at"},
	{"work_sessions", "updated_at"},
	{"work_session_primer_refs", "attached_at"},
	{"work_session_waivers", "attached_at"},
}

// migrateV40ToV41 rewrites every timestamp value in v41TimestampColumns from the
// legacy variable-precision spelling to the canonical fixed-width nanosecond
// form. It runs inside the migration transaction (single connection,
// PRAGMA foreign_keys=OFF), so all UPDATEs commit atomically with the
// schema_version bump.
//
// Unparseable legacy values (foreign or corrupt rows) are left untouched and
// logged rather than aborting DB open: refusing to open a local audit database
// over one bad row is worse than skipping it, and a warning still surfaces the
// anomaly instead of hiding it.
func migrateV40ToV41(tx *sql.Tx) error {
	// Cache each table's present columns so the migration is robust to databases
	// (and minimal migration-test fixtures) where a table or column does not yet
	// exist at this point in the chain. A forward-migrated real DB carries every
	// column by v40, but partial fixtures may not — skipping absent columns is
	// correct either way and never mutates data.
	tableCols := make(map[string]map[string]bool)

	var totalSkipped int
	for _, c := range v41TimestampColumns {
		cols, ok := tableCols[c.table]
		if !ok {
			present, err := txTableColumns(tx, c.table)
			if err != nil {
				return fmt.Errorf("migrating v40->v41 (inspecting %s): %w", c.table, err)
			}
			cols = present
			tableCols[c.table] = cols
		}
		if !cols[c.column] {
			// Table or column absent in this database — nothing to normalize.
			continue
		}
		skipped, err := normalizeTimestampColumn(tx, c.table, c.column)
		if err != nil {
			return fmt.Errorf("migrating v40->v41 (%s.%s): %w", c.table, c.column, err)
		}
		totalSkipped += skipped
	}
	if totalSkipped > 0 {
		slog.Warn("v40->v41 timestamp normalization skipped unparseable values",
			"skipped_rows", totalSkipped)
	}
	return nil
}

// txTableColumns returns the set of column names for table, read via
// PRAGMA table_info on the migration transaction. It returns an empty set (and
// nil error) when the table does not exist. The table name originates solely
// from the compile-time v41TimestampColumns list, never user input.
func txTableColumns(tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

// normalizeTimestampColumn rewrites non-null, non-empty values of table.column
// to fixed-width nanosecond format, returning the count of values it could not
// parse (and therefore left unchanged). The table and column identifiers come
// exclusively from the compile-time v41TimestampColumns list, never user input.
func normalizeTimestampColumn(tx *sql.Tx, table, column string) (skipped int, err error) {
	// Read all (rowid, value) pairs first, then issue UPDATEs. SQLite with a
	// single connection cannot interleave an open read cursor with writes on the
	// same table, so the cursor must be fully drained before the first UPDATE.
	rows, err := tx.Query(fmt.Sprintf(
		`SELECT rowid, %s FROM %s WHERE %s IS NOT NULL AND %s != ''`,
		column, table, column, column,
	))
	if err != nil {
		return 0, fmt.Errorf("selecting rows: %w", err)
	}

	type pending struct {
		rowid    int64
		newValue string
	}
	var updates []pending

	for rows.Next() {
		var rowid int64
		var value string
		if scanErr := rows.Scan(&rowid, &value); scanErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scanning row: %w", scanErr)
		}
		parsed, parseErr := time.Parse(time.RFC3339Nano, value)
		if parseErr != nil {
			slog.Warn("v40->v41 leaving unparseable timestamp unchanged",
				"table", table, "column", column, "rowid", rowid, "value", value, "error", parseErr)
			skipped++
			continue
		}
		fixed := formatTime(parsed)
		if fixed != value {
			updates = append(updates, pending{rowid: rowid, newValue: fixed})
		}
	}
	if iterErr := rows.Err(); iterErr != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterating rows: %w", iterErr)
	}
	if closeErr := rows.Close(); closeErr != nil {
		return 0, fmt.Errorf("closing rows: %w", closeErr)
	}

	if len(updates) == 0 {
		return skipped, nil
	}

	// Prepared statement: the same UPDATE is issued once per changed row, so
	// preparing it outside the loop avoids re-parsing the SQL for each row on
	// large audit-trail fixtures.
	stmt, err := tx.Prepare(fmt.Sprintf(`UPDATE %s SET %s = ? WHERE rowid = ?`, table, column))
	if err != nil {
		return 0, fmt.Errorf("preparing update: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	for _, u := range updates {
		if _, execErr := stmt.Exec(u.newValue, u.rowid); execErr != nil {
			return 0, fmt.Errorf("updating rowid %d: %w", u.rowid, execErr)
		}
	}
	return skipped, nil
}
