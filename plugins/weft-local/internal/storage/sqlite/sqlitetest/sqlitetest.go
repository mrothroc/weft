// Package sqlitetest provides test-only bypass helpers for the plugin
// SQLite store. It exists so the test bypasses (raw SQL execution and
// forced-status planting that deliberately violates lifecycle CHECK
// constraints) do NOT ship in the production build of
// plugins/weft-local/internal/storage/sqlite — that package previously
// carried these helpers in a non-_test.go file, dragging the testing
// package into the production binary.
//
// The helpers are exported FREE FUNCTIONS operating on a *sqlite.SQLiteStore
// via its exported DB() accessor (white-box test access, same module). They
// are usable from any package's tests — the in-package sqlite tests, the
// service/pluginserver tests, and the host e2e suite — without the bypass
// surface being reachable from production code.
//
// Usage is test-only: every function takes a *testing.T and fails the test
// on error.
package sqlitetest

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Exec runs raw SQL against the store's database for test setup. It must ONLY
// be used in tests to manipulate timestamps or other fields the normal API
// does not allow setting directly.
func Exec(t *testing.T, store *sqlite.SQLiteStore, ctx context.Context, query string, args ...any) {
	t.Helper()
	if _, err := store.DB().ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("sqlitetest.Exec: %v", err)
	}
}

// ForceTaskStatus writes a task status + claimed_by bypassing the DB-level
// lifecycle CHECK constraints. This is the only safe way to plant
// pre-invariant "malformed" rows (e.g. in_progress with empty claimed_by) for
// repair/recovery tests after v31 added the in_progress CHECK constraint.
//
// It rebuilds the tasks table without lifecycle CHECKs, applies the raw
// UPDATE, and leaves the table that way: after this helper returns, `tasks`
// has NO lifecycle CHECKs, NO priority/estimated_hours CHECKs, and no
// foreign-key clauses, for the remainder of the test. Callers that need the
// constrained shape back must not rely on this helper to restore it.
//
// The shadow shape is derived from the live table, not hand-copied: columns
// come from PRAGMA table_info (name, type, NOT NULL, DEFAULT verbatim, primary
// key) and indexes from sqlite_master, so a column or index added to `tasks` is
// carried through the rebuild instead of being silently dropped. What
// derivation cannot carry is refused loudly rather than dropped: hidden or
// generated columns (present only in table_xinfo), UNIQUE-constraint
// auto-indexes (sql IS NULL), COLLATE clauses (absent from table_info), and
// composite primary keys.
func ForceTaskStatus(t *testing.T, store *sqlite.SQLiteStore, taskID, status, claimedBy string) {
	t.Helper()
	db := store.DB()

	columns, err := deriveShadowColumns(db, "tasks")
	if err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus derive shadow columns: %v", err)
	}
	indexes, err := captureTaskIndexSQL(db, "tasks")
	if err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus capture indexes: %v", err)
	}

	// Pin one connection for the pragma, the rebuild and the re-enable:
	// foreign_keys is connection-local and every pooled connection opens with
	// it ON, so a rebuild on a different pooled connection would cascade-delete
	// child rows.
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus pin connection: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// Relax foreign keys OUTSIDE the transaction: a PRAGMA issued inside an open
	// transaction is a silent no-op, and the deferred re-enable must run after
	// the transaction has resolved.
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus PRAGMA foreign_keys=OFF: %v", err)
	}
	var fkOff int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fkOff); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus read back PRAGMA foreign_keys after OFF: %v", err)
	}
	if fkOff != 0 {
		t.Fatalf("sqlitetest.ForceTaskStatus PRAGMA foreign_keys=OFF did not take effect (reads %d); refusing to rebuild", fkOff)
	}
	// Re-enable via defer so an intervening t.Fatalf cannot leave foreign_keys
	// OFF on this connection and leak the relaxed state into later operations.
	// t.Errorf (not Fatalf) avoids a second runtime.Goexit while unwinding.
	defer func() {
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
			t.Errorf("sqlitetest.ForceTaskStatus PRAGMA foreign_keys=ON: %v", err)
			return
		}
		var fkOn int
		if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fkOn); err != nil {
			t.Errorf("sqlitetest.ForceTaskStatus read back PRAGMA foreign_keys after ON: %v", err)
			return
		}
		if fkOn != 1 {
			t.Errorf("sqlitetest.ForceTaskStatus PRAGMA foreign_keys after ON reads %d, want 1", fkOn)
		}
	}()

	// Rebuild inside one transaction so any failure rolls back and the original
	// tasks table (rows included) survives intact. With SetMaxOpenConns(1) the
	// pinned connection is the only one, so every statement below must go
	// through tx — a db.Exec here would deadlock.
	tx, err := sqlite.BeginConnTx(ctx, conn, nil)
	if err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus begin rebuild transaction: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	names := make([]string, len(columns))
	decls := make([]string, len(columns))
	for i, c := range columns {
		names[i] = quoteIdent(c.name)
		decls[i] = c.ddl
	}
	if _, err := tx.Exec(`CREATE TABLE _tasks_force (` + strings.Join(decls, ", ") + `)`); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus CREATE shadow table _tasks_force: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO _tasks_force (` + strings.Join(names, ", ") +
		`) SELECT ` + strings.Join(names, ", ") + ` FROM ` + quoteIdent("tasks")); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus INSERT copy into _tasks_force: %v", err)
	}
	var sourceRows, copiedRows int
	if err := tx.QueryRow(`SELECT count(*) FROM tasks`).Scan(&sourceRows); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus count(*) FROM tasks: %v", err)
	}
	if err := tx.QueryRow(`SELECT count(*) FROM _tasks_force`).Scan(&copiedRows); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus count(*) FROM _tasks_force: %v", err)
	}
	if sourceRows != copiedRows {
		t.Fatalf("sqlitetest.ForceTaskStatus copy verification: tasks has %d rows, _tasks_force has %d; refusing to DROP", sourceRows, copiedRows)
	}
	if _, err := tx.Exec(`DROP TABLE tasks`); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus DROP TABLE tasks: %v", err)
	}
	if _, err := tx.Exec(`ALTER TABLE _tasks_force RENAME TO tasks`); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus RENAME _tasks_force TO tasks: %v", err)
	}
	for _, stmt := range indexes {
		if _, err := tx.Exec(stmt); err != nil {
			t.Fatalf("sqlitetest.ForceTaskStatus recreate index %q: %v", stmt, err)
		}
	}

	// Write the forced status (no lifecycle CHECKs present, so UPDATE succeeds).
	// Exactly one row must change: zero means the task id was not found, and a
	// test that planted nothing must not proceed as if it had.
	res, err := tx.Exec(
		`UPDATE tasks SET status = ?, claimed_by = ?, claimed_at = NULL WHERE id = ?`,
		status, claimedBy, taskID,
	)
	if err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus UPDATE forced status: %v", err)
	}
	updated, err := res.RowsAffected()
	if err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus UPDATE forced status rows affected: %v", err)
	}
	if updated != 1 {
		t.Fatalf("sqlitetest.ForceTaskStatus UPDATE forced status: %d rows affected for task %q, want 1", updated, taskID)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("sqlitetest.ForceTaskStatus commit rebuild transaction: %v", err)
	}
}

// collateKeyword matches COLLATE as an SQL keyword, not as part of an
// identifier such as collated_at.
var collateKeyword = regexp.MustCompile(`(?i)\bCOLLATE\b`)

// shadowColumn is one column of the derived shadow table, carrying the
// verbatim type and constraints PRAGMA table_info reported.
type shadowColumn struct {
	name string
	ddl  string
}

// deriveShadowColumns reads the live table shape and builds a shadow column
// list that preserves every column's name, type, NOT NULL flag, DEFAULT
// (verbatim) and primary-key position, while omitting table-level CHECK and
// foreign-key clauses by construction. It returns an error rather than
// deriving a lossy shadow: a hidden or generated column (visible only in
// table_xinfo) or a COLLATE clause (absent from table_info) would otherwise be
// silently dropped by the rebuild. A composite primary key is refused for the
// same reason.
func deriveShadowColumns(db *sql.DB, tableName string) ([]shadowColumn, error) {
	infoCount, err := pragmaRowCount(db, "table_info", tableName)
	if err != nil {
		return nil, fmt.Errorf("PRAGMA table_info(%s): %w", tableName, err)
	}
	xinfoCount, err := pragmaRowCount(db, "table_xinfo", tableName)
	if err != nil {
		return nil, fmt.Errorf("PRAGMA table_xinfo(%s): %w", tableName, err)
	}
	if infoCount != xinfoCount {
		return nil, fmt.Errorf("pragma table_xinfo(%s) reports %d columns but table_info reports %d: hidden/generated columns cannot be carried by the shadow", tableName, xinfoCount, infoCount)
	}
	var tableSQL sql.NullString
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, tableName).Scan(&tableSQL); err != nil {
		return nil, fmt.Errorf("reading sqlite_master sql for %s: %w", tableName, err)
	}
	if collateKeyword.MatchString(tableSQL.String) {
		return nil, fmt.Errorf("table %s declares a COLLATE clause that PRAGMA table_info does not report and the shadow cannot carry", tableName)
	}
	if err := rejectUniqueAutoIndexes(db, tableName); err != nil {
		return nil, err
	}

	rows, err := db.Query(`SELECT cid, name, type, "notnull", dflt_value, pk FROM pragma_table_info(?)`, tableName)
	if err != nil {
		return nil, fmt.Errorf("PRAGMA table_info(%s): %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()

	var columns []shadowColumn
	pkColumns := 0
	for rows.Next() {
		var cid, notnull, pk int
		var name, columnType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notnull, &dflt, &pk); err != nil {
			return nil, fmt.Errorf("scan PRAGMA table_info(%s): %w", tableName, err)
		}
		ddl := quoteIdent(name)
		if columnType != "" {
			ddl += " " + columnType
		}
		if notnull != 0 {
			ddl += " NOT NULL"
		}
		if dflt.Valid {
			ddl += " DEFAULT " + dflt.String
		}
		if pk > 0 {
			pkColumns++
			ddl += " PRIMARY KEY"
		}
		columns = append(columns, shadowColumn{name: name, ddl: ddl})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate PRAGMA table_info(%s): %w", tableName, err)
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("PRAGMA table_info(%s) returned no columns; refusing to derive a shadow", tableName)
	}
	if pkColumns > 1 {
		return nil, fmt.Errorf("table %s has a composite primary key (%d columns) that per-column PRIMARY KEY clauses cannot carry", tableName, pkColumns)
	}
	return columns, nil
}

// pragmaRowCount returns how many rows a table_info/table_xinfo PRAGMA reports
// for tableName, via SQLite's table-valued pragma functions so the table name
// is a bound parameter and never concatenated into SQL.
func pragmaRowCount(db *sql.DB, pragma, tableName string) (int, error) {
	var query string
	switch pragma {
	case "table_info":
		query = `SELECT count(*) FROM pragma_table_info(?)`
	case "table_xinfo":
		query = `SELECT count(*) FROM pragma_table_xinfo(?)`
	default:
		return 0, fmt.Errorf("unsupported pragma %q", pragma)
	}
	var count int
	if err := db.QueryRow(query, tableName).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// captureTaskIndexSQL returns the CREATE INDEX statements for tableName,
// captured before the rebuild drops the table so they can be replayed verbatim
// after the rename. It refuses when the table carries a UNIQUE-constraint
// auto-index: those are not re-creatable from sqlite_master (sql IS NULL) and
// the derived DDL does not carry UNIQUE, so they would be silently dropped.
func captureTaskIndexSQL(db *sql.DB, tableName string) ([]string, error) {
	if err := rejectUniqueAutoIndexes(db, tableName); err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT sql FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL`, tableName)
	if err != nil {
		return nil, fmt.Errorf("capture index SQL for %s: %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()

	var statements []string
	for rows.Next() {
		var stmt string
		if err := rows.Scan(&stmt); err != nil {
			return nil, fmt.Errorf("scan index SQL for %s: %w", tableName, err)
		}
		statements = append(statements, stmt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate index SQL for %s: %w", tableName, err)
	}
	return statements, nil
}

// rejectUniqueAutoIndexes errors if pragma_index_list reports an index with
// origin 'u' (a UNIQUE table/column constraint), which has no re-creatable SQL.
func rejectUniqueAutoIndexes(db *sql.DB, tableName string) error {
	rows, err := db.Query(`SELECT seq, name, "unique", origin, partial FROM pragma_index_list(?)`, tableName)
	if err != nil {
		return fmt.Errorf("PRAGMA index_list(%s): %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var seq, unique, partial int
		var name, origin string
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			return fmt.Errorf("scan PRAGMA index_list(%s): %w", tableName, err)
		}
		if origin == "u" {
			return fmt.Errorf("table %s has UNIQUE-constraint index %q (origin 'u'): its SQL is not re-creatable and the shadow cannot carry UNIQUE", tableName, name)
		}
	}
	return rows.Err()
}

// quoteIdent wraps a SQLite identifier in double quotes, escaping any embedded
// double quote so a derived column name cannot break out of the DDL.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
