package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestSourceModeEffectKeepsNativeReservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	other.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE records(id TEXT)`); err != nil {
		t.Fatal(err)
	}
	checked := false
	err = WithSourceModeEffect(t.Context(), db, func(context.Context, *sql.Conn) error { checked = true; return nil }, func(c *sql.Conn) error {
		if !checked {
			t.Fatal("mode effect preceded owner check")
		}
		if _, err := other.Exec(`BEGIN IMMEDIATE`); err == nil {
			_, _ = other.Exec(`ROLLBACK`)
			t.Fatal("competing owner crossed retained reservation")
		}
		_, err := c.ExecContext(t.Context(), `PRAGMA journal_mode=WAL`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.Exec(`BEGIN IMMEDIATE`); err != nil {
		t.Fatal("reservation leaked", err)
	}
	if _, err = other.Exec(`ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if err = other.Close(); err != nil {
		t.Fatal(err)
	}
	denied := errors.New("owner fenced")
	err = WithSourceModeEffect(t.Context(), db, func(context.Context, *sql.Conn) error { return denied }, func(*sql.Conn) error { t.Fatal("refused owner effect ran"); return nil })
	if !errors.Is(err, denied) {
		t.Fatal(err)
	}
}
