package admissionstore

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

type walAssignmentObserver struct {
	*sql.DB
	assignments int
}

func (o *walAssignmentObserver) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if query == "PRAGMA journal_mode=WAL" {
		o.assignments++
	}
	return o.DB.ExecContext(ctx, query, args...)
}

func TestWarmOpenDoesNotAssignWAL(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	db.SetMaxOpenConns(1)
	observer := &walAssignmentObserver{DB: db}
	if err := ensureWAL(t.Context(), observer); err != nil {
		t.Fatal(err)
	}
	if observer.assignments != 1 {
		t.Fatalf("cold open WAL assignments = %d, want 1", observer.assignments)
	}
	observer.assignments = 0
	if err := ensureWAL(t.Context(), observer); err != nil {
		t.Fatal(err)
	}
	if observer.assignments != 0 {
		t.Fatalf("warm open repeated WAL assignment: %d", observer.assignments)
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode %q: %v", mode, err)
	}
}
