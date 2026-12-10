package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// TestNewSetsBusyTimeoutBeforeSwitchingToWAL pins the pragma order New depends
// on when the database file is already open elsewhere.
//
// Switching a database to WAL needs an exclusive lock, and New routinely runs
// while another process or connection holds the same file (a second plugin
// process, a reader, a migration tool). A busy timeout installed BEFORE the
// switch makes that lock wait a bounded moment; a busy timeout installed after
// it leaves the switch to fail at once with SQLITE_BUSY, so New returns an
// error and the caller cannot open its own store at all. The reader below is a
// second connection holding a shared read lock and releasing it well inside the
// busy timeout, so a correctly ordered New waits and succeeds while a
// mis-ordered one fails immediately.
func TestNewSetsBusyTimeoutBeforeSwitchingToWAL(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "sdlc.db")

	// Create the file first, in the default rollback-journal mode: the switch to
	// WAL is what needs the exclusive lock. A bare driver open is enough — going
	// through New here would already have switched the file to WAL.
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
	// correctly ordered New succeeds without the test waiting long.
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = tx.Rollback()
	}()

	store, err := New(dbPath, filepath.Dir(dbPath), false)
	if err != nil {
		t.Fatalf("New while another connection holds a read lock: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}
