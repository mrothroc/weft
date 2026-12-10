package weftlocal

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	nativeSQLite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestMapErrorSQLiteBusy(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journalMode); err != nil || journalMode != "wal" {
		t.Fatalf("enabling WAL: mode=%q, err=%v", journalMode, err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE contention (value INTEGER)"); err != nil {
		t.Fatal(err)
	}
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err := writer.ExecContext(ctx, "INSERT INTO contention VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	other, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if _, err := other.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	_, busy := other.ExecContext(ctx, "INSERT INTO contention VALUES (2)")
	reader, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback() }()
	var rows int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM contention").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("establishing the read snapshot: rows=%d, err=%v", rows, err)
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	_, busySnapshot := reader.ExecContext(ctx, "INSERT INTO contention VALUES (2)")
	for _, tc := range []struct {
		name string
		code int
		err  error
	}{
		{"SQLITE_BUSY", sqlite3.SQLITE_BUSY, busy},
		{"SQLITE_BUSY_SNAPSHOT", sqlite3.SQLITE_BUSY_SNAPSHOT, busySnapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var nativeErr *nativeSQLite.Error
			if !errors.As(tc.err, &nativeErr) || nativeErr.Code() != tc.code {
				t.Fatalf("fixture did not produce SQLite code %d: %v", tc.code, tc.err)
			}
			got := mapError(fmt.Errorf("updating task: %w", tc.err), "task")
			var protocolErr *ProtocolError
			if !errors.As(got, &protocolErr) || protocolErr.Code != transport.ProtocolCodeConflict {
				t.Fatalf("mapError(%v) = %v, want protocol code %s", tc.err, got, transport.ProtocolCodeConflict)
			}
			if !strings.Contains(protocolErr.Message, "store was busy") || !strings.Contains(protocolErr.Message, "retry") {
				t.Fatalf("mapError(%v) = %v, want retry guidance", tc.err, got)
			}
		})
	}
	_, unrelated := reader.ExecContext(ctx, "SELECT * FROM missing_table")
	var nativeErr *nativeSQLite.Error
	if !errors.As(unrelated, &nativeErr) || nativeErr.Code() != sqlite3.SQLITE_ERROR {
		t.Fatalf("fixture did not produce SQLITE_ERROR: %v", unrelated)
	}
	for _, err := range []error{unrelated, errors.New("database is locked (517)")} {
		var protocolErr *ProtocolError
		got := mapError(err, "task")
		if !errors.As(got, &protocolErr) || protocolErr.Code != transport.ProtocolCodeInternalFallback {
			t.Fatalf("mapError(%v) = %v, want protocol code %s", err, got, transport.ProtocolCodeInternalFallback)
		}
	}
}
