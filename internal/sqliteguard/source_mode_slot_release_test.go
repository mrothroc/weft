package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSourceModeDiscardReleasesPoolSlot(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	var discarded *sql.Conn
	err = WithSourceModeEffect(t.Context(), db, func(context.Context, *sql.Conn) error { return nil }, func(c *sql.Conn) error {
		discarded = c
		_, e := c.ExecContext(t.Context(), `PRAGMA cache_size=123; PRAGMA journal_mode=WAL`)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = discarded.Close() }() // Also clean up the deliberately leaked mutant.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	fresh, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("discarded connection leaked pool slot: %v", err)
	}
	defer func() { _ = fresh.Close() }()
	var mode string
	var cacheSize int
	if err = fresh.QueryRowContext(ctx, `PRAGMA locking_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if err = fresh.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		t.Fatal(err)
	}
	if mode != "normal" || cacheSize == 123 {
		t.Fatalf("discarded native connection reused: locking_mode=%q cache_size=%d", mode, cacheSize)
	}
	if err = discarded.PingContext(ctx); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("discarded Conn is not closed: %v", err)
	}
}
