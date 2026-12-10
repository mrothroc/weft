package escalation

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// TestNewStoreSetsBusyTimeoutBeforeSwitchingToWAL pins the pragma order NewStore
// depends on when another connection already holds the database file.
//
// Switching a database to WAL needs an exclusive lock. NewStore's real callers
// run while other connections hold the same file (the plugin writes an
// escalation into the project's daemon.db while readers poll it), so the switch
// can meet a shared read lock. A busy timeout installed BEFORE the switch makes
// that lock wait; a busy timeout installed after it leaves the switch to fail
// immediately with SQLITE_BUSY. A failed NewStore drops the escalation on the
// floor, which observers see much later as "no such table: escalations".
//
// The reader below is a second connection holding a shared read lock and
// releasing it well inside the busy timeout, so a correctly ordered NewStore
// waits and succeeds while a mis-ordered one fails straight away.
func TestNewStoreSetsBusyTimeoutBeforeSwitchingToWAL(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "daemon.db")

	// Create the file first, in the default rollback-journal mode: the switch to
	// WAL is what needs the exclusive lock.
	created, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for setup: %v", err)
	}
	if _, err := created.Exec("CREATE TABLE seed (id INTEGER)"); err != nil {
		t.Fatalf("create seed table: %v", err)
	}
	if err := created.Close(); err != nil {
		t.Fatalf("close setup connection: %v", err)
	}

	reader, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	reader.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = reader.Close() })

	tx, err := reader.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("begin reader transaction: %v", err)
	}
	var seeded int
	if err := tx.QueryRow("SELECT count(*) FROM seed").Scan(&seeded); err != nil {
		t.Fatalf("read under shared lock: %v", err)
	}

	// The reader releases its shared lock well inside the busy timeout, so a
	// correctly ordered NewStore succeeds without the test waiting long.
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = tx.Rollback()
	}()

	store, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore while another connection holds a read lock: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

// A real shared lock plus busy_timeout=0 makes the WAL helper exercise its own
// retry budget. It must not spin forever or convert exhaustion into success.
func TestEnableWALDeadlineAndRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	if _, err = holder.Exec("CREATE TABLE seed (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	tx, err := holder.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var count int
	if err = tx.QueryRow("SELECT count(*) FROM seed").Scan(&count); err != nil {
		t.Fatal(err)
	}
	opener, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opener.Close() }()
	opener.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err = sqliteguard.WithSourceWAL(ctx, opener, func(context.Context, *sql.Conn) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held lock: %v", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(t.Context(), time.Second)
	defer cancel2()
	if err = sqliteguard.WithSourceWAL(ctx2, opener, func(context.Context, *sql.Conn) error { return nil }); err != nil {
		t.Fatalf("released lock: %v", err)
	}
	var mode string
	if err = opener.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("mode=%q error=%v", mode, err)
	}
}

func TestEnableWALDoesNotRetryNonBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	if err := os.WriteFile(path, []byte("not a sqlite database"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err = sqliteguard.WithSourceWAL(ctx, db, func(context.Context, *sql.Conn) error { return nil })
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code() != sqlite3.SQLITE_NOTADB {
		t.Fatalf("expected original corruption error: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatalf("non-BUSY error retried until deadline: %v", err)
	}
}
