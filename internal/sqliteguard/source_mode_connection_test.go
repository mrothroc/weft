package sqliteguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"testing"

	native "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestSourceWALPreservesPooledConnectionSettings(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=4321; PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	if err = WithSourceWAL(t.Context(), db, func(context.Context, *sql.Conn) error { return nil }); err != nil {
		t.Fatal(err)
	}
	var busy, foreign int
	if err = db.QueryRow(`PRAGMA busy_timeout`).Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(`PRAGMA foreign_keys`).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if busy != 4321 || foreign != 1 {
		t.Fatalf("WAL fast path lost connection settings: busy=%d foreign_keys=%d", busy, foreign)
	}
}

func TestGuardOwnerReadContentionRemainsNative(t *testing.T) {
	_, c, wrapped := testConnection(t)
	// No domain schema is needed: exclusive locking prevents even the owner's
	// sqlite_master lookup, independently of what its control table contains.
	var path string
	if err := c.QueryRowContext(OwnerReadContext(t.Context()), `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(t.Context(), `CREATE TABLE owner_control(singleton INTEGER PRIMARY KEY,phase TEXT,epoch INTEGER,plan BLOB,permit_active INTEGER,migration_id TEXT,source_fingerprint TEXT,mapping_digest TEXT,provider_namespace TEXT,repo_root TEXT); INSERT INTO owner_control VALUES(1,'legacy',0,'{}',0,'','','','','')`); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if _, err = other.Exec(`BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = other.Exec(`ROLLBACK`) }()
	wrapped.b.Enable()
	err = wrapped.check(t.Context(), "SELECT")
	var n *native.Error
	if !errors.As(err, &n) || n.Code()&0xff != sqlite3.SQLITE_BUSY {
		t.Fatalf("owner contention became maintenance refusal: %v", err)
	}
}

func TestSourceOwnerReadContentionRetriesUnderReservation(t *testing.T) {
	busy := sourceModeBusy(t)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	checks, effects := 0, 0
	err = WithSourceModeEffect(t.Context(), db, func(context.Context, *sql.Conn) error {
		checks++
		if checks == 1 {
			return ownerReadError(busy, "state_unavailable")
		}
		return nil
	}, func(*sql.Conn) error { effects++; return nil })
	if err != nil || checks != 2 || effects != 1 {
		t.Fatalf("owner read contention was not retried: checks=%d effects=%d error=%v", checks, effects, err)
	}
	for _, reason := range []string{"writer_blocked", "state_unavailable"} {
		refusal := &MaintenanceError{Reason: reason, SessionID: "session"}
		checks = 0
		err = WithSourceModeEffect(t.Context(), db, func(context.Context, *sql.Conn) error { checks++; return refusal }, func(*sql.Conn) error { t.Fatal("refused effect ran"); return nil })
		if checks != 1 || !errors.Is(err, refusal) {
			t.Fatalf("genuine owner refusal retried: checks=%d error=%v", checks, err)
		}
	}
}

func TestSourceWALFastPathRefusesOwner(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	refusal := &MaintenanceError{Reason: "writer_blocked", SessionID: "session"}
	checks := 0
	err = WithSourceWAL(t.Context(), db, func(context.Context, *sql.Conn) error { checks++; return refusal })
	if checks != 1 || !errors.Is(err, refusal) {
		t.Fatalf("WAL fast path bypassed owner check: checks=%d error=%v", checks, err)
	}
}

type cancelReservationConnection struct {
	driverConnection
	cancel context.CancelFunc
}

func (c *cancelReservationConnection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.driverConnection.ExecContext(ctx, q, args)
	if err == nil && q == "BEGIN IMMEDIATE" {
		c.cancel()
	}
	return result, err
}

func TestSourceFileExpiredReservationNeverChecksOwner(t *testing.T) {
	db, c, wrapped := testConnection(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wrapped.raw = &cancelReservationConnection{driverConnection: wrapped.raw, cancel: cancel}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	checks, effects := 0, 0
	err := WithSourceFileEffect(ctx, db, func(context.Context, *sql.Conn) error {
		checks++
		return &MaintenanceError{Reason: "state_unavailable"}
	}, func() error { effects++; return nil })
	if !errors.Is(err, context.Canceled) || checks != 0 || effects != 0 {
		t.Fatalf("expired reservation reached owner check: checks=%d effects=%d error=%v", checks, effects, err)
	}
}

func TestSourceFileCancellationDuringOwnerReadNeverStartsEffect(t *testing.T) {
	db, c, _ := testConnection(t)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks, effects := 0, 0
	err := WithSourceFileEffect(ctx, db, func(context.Context, *sql.Conn) error { checks++; cancel(); return nil }, func() error { effects++; return nil })
	if !errors.Is(err, context.Canceled) || checks != 1 || effects != 0 {
		t.Fatalf("canceled owner read started file effect: checks=%d effects=%d error=%v", checks, effects, err)
	}
}
