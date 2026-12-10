package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func sourceModeBusy(t *testing.T) error {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(`CREATE TABLE records(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.ExecContext(t.Context(), `ROLLBACK`) }()
	_, err = db.Exec(`BEGIN IMMEDIATE`)
	if err == nil {
		t.Fatal("missing contention error")
	}
	return err
}

func TestSourceModeRetriesBusyWithinCallerBound(t *testing.T) {
	busy := sourceModeBusy(t)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	checks, attempts := 0, 0
	err = WithSourceModeEffect(t.Context(), db, func(context.Context, *sql.Conn) error { checks++; return nil }, func(*sql.Conn) error {
		attempts++
		if attempts < 3 {
			return busy
		}
		return nil
	})
	if err != nil || attempts != 3 || checks != 3 {
		t.Fatalf("BUSY retry missing: attempts=%d checks=%d error=%v", attempts, checks, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attempts = 0
	err = WithSourceModeEffect(ctx, db, func(context.Context, *sql.Conn) error { return nil }, func(*sql.Conn) error {
		attempts++
		if attempts == 3 {
			cancel()
		}
		return busy
	})
	if !errors.Is(err, context.Canceled) || attempts != 3 {
		t.Fatalf("retry escaped caller bound: attempts=%d error=%v", attempts, err)
	}
}

func TestSourceModeOwnerRefusalIsNotRetried(t *testing.T) {
	busy := sourceModeBusy(t)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks := 0
	err = WithSourceModeEffect(ctx, db, func(context.Context, *sql.Conn) error {
		checks++
		if checks == 2 {
			cancel()
		}
		return busy
	}, func(*sql.Conn) error { t.Fatal("refused owner effect ran"); return nil })
	if checks != 1 || !errors.Is(err, busy) {
		t.Fatalf("owner refusal retried: checks=%d error=%v", checks, err)
	}
}

// An opener that lost publication must not demand an exclusive lock from a
// successful publisher whose ordinary reader connection is still open.
func TestSourceWALConcurrentPublisherKeepsReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	publisher, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = publisher.Close() }()
	if _, err = publisher.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE records(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	reader, err := publisher.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback() }()
	var count int
	if err = reader.QueryRow(`SELECT count(*) FROM records`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	opener, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opener.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	checked := false
	if err = WithSourceWAL(ctx, opener, func(context.Context, *sql.Conn) error { checked = true; return nil }); err != nil || !checked {
		t.Fatalf("published WAL excluded ordinary reader: checked=%v error=%v", checked, err)
	}
	denied := errors.New("owner fenced")
	if err = WithSourceWAL(ctx, opener, func(context.Context, *sql.Conn) error { return denied }); !errors.Is(err, denied) {
		t.Fatalf("published WAL bypassed owner refusal: %v", err)
	}
}
