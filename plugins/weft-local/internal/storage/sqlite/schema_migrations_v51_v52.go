package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// migrateV51ToV52 widens session terminal vocabulary and persists execution
// correlation. The migration runner disables/restores FK enforcement on the
// same connection outside this transaction; surviving child rows are preserved.
func migrateV51ToV52(tx *sql.Tx) error {
	if err := widenWorkSessionStatuses(tx); err != nil {
		return err
	}
	var name string
	err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='gate_checkpoints'`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrating v51->v52 (checkpoint table): %w", err)
	}
	exists, err := tableColumnExists(tx, "gate_checkpoints", "execution_id")
	if err != nil {
		return fmt.Errorf("migrating v51->v52 (execution column): %w", err)
	}
	if !exists {
		if _, err := tx.Exec(`ALTER TABLE gate_checkpoints ADD COLUMN execution_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("migrating v51->v52 (execution identity): %w", err)
		}
	}
	return nil
}

func widenWorkSessionStatuses(tx *sql.Tx) error {
	var ddl string
	err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='work_sessions'`).Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrating v51->v52 (session table): %w", err)
	}
	if strings.Contains(ddl, "'revoked'") && strings.Contains(ddl, "'cancelled'") {
		return nil
	}
	const previous = "('active','ended','abandoned')"
	if strings.Count(ddl, previous) != 1 {
		return fmt.Errorf("migrating v51->v52: unrecognized work_sessions status constraint")
	}
	// Derive the new table from the stored DDL so the rebuild retains every
	// original column, default and constraint rather than copying a stale list.
	widened := strings.Replace(ddl, previous, "('active','ended','abandoned','revoked','cancelled')", 1)
	renamed := false
	for _, declaration := range []string{
		"TABLE IF NOT EXISTS work_sessions", "TABLE work_sessions",
		`TABLE IF NOT EXISTS "work_sessions"`, `TABLE "work_sessions"`,
	} {
		if strings.Contains(widened, declaration) {
			widened = strings.Replace(widened, declaration, "TABLE _work_sessions_v52", 1)
			renamed = true
			break
		}
	}
	if !renamed {
		return fmt.Errorf("migrating v51->v52: unrecognized work_sessions table declaration")
	}
	rows, err := tx.Query(`SELECT sql FROM sqlite_master WHERE type='index' AND tbl_name='work_sessions' AND sql IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("migrating v51->v52 (session indexes): %w", err)
	}
	var indexes []string
	for rows.Next() {
		var index string
		if err := rows.Scan(&index); err != nil {
			_ = rows.Close()
			return err
		}
		indexes = append(indexes, index)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	statements := []string{
		widened,
		`INSERT INTO _work_sessions_v52 SELECT * FROM work_sessions`,
		`DROP TABLE work_sessions`,
		`ALTER TABLE _work_sessions_v52 RENAME TO work_sessions`,
	}
	statements = append(statements, indexes...)
	for _, stmt := range statements {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("migrating v51->v52 (session rebuild): %w", err)
		}
	}
	return nil
}
