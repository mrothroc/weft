// Package adhoclegacy owns a frozen pre-reference journal fixture shared by
// production-opener and provider integration tests. It supplies no authority.
package adhoclegacy

import (
	"database/sql"
	_ "embed"
	"errors"
	"testing"

	_ "modernc.org/sqlite"
)

//go:embed journal.sql
var historical string

func CreateJournal(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	err = db.QueryRowContext(t.Context(), "PRAGMA journal_mode=WAL").Scan(&mode)
	if err != nil || mode != "wal" {
		t.Fatalf("legacy fixture WAL mode = %q, %v", mode, errors.Join(err, db.Close()))
	}
	_, err = db.ExecContext(t.Context(), historical)
	if err = errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}
