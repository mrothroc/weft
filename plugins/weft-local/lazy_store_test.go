package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"

	_ "modernc.org/sqlite"
)

// writeForeignDB creates a database whose _weft_meta.schema_version matches the
// current plugin SchemaVersion but whose task_status_log carries the old
// monolith shape (old_status/new_status instead of from_status/to_status). A
// fresh, healthy plugin DB is created first, then task_status_log is rebuilt
// into the foreign shape. Returns the db path.
func writeForeignDB(t *testing.T, dir string) string {
	t.Helper()
	dbPath := filepath.Join(dir, "weft.db")

	s, err := sqlite.New(dbPath, dir, false)
	if err != nil {
		t.Fatalf("sqlite.New (seed): %v", err)
	}
	db := s.DB()
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling FK: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE task_status_log`); err != nil {
		t.Fatalf("dropping task_status_log: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE task_status_log (
		id          TEXT PRIMARY KEY,
		task_id     TEXT NOT NULL,
		old_status  TEXT NOT NULL,
		new_status  TEXT NOT NULL,
		changed_by  TEXT NOT NULL,
		changed_at  TEXT NOT NULL,
		reason      TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		t.Fatalf("creating foreign task_status_log: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("closing seed store: %v", err)
	}
	return dbPath
}

// TestLazyStore_ForeignDB_NoOpenAtConstruction is the Bug A unit: constructing
// the plugin against a foreign DB must SUCCEED (no eager open, so the stdio
// handshake never fails) and must not touch the database file (no WAL/SHM
// sidecars appear until first use).
func TestLazyStore_ForeignDB_NoOpenAtConstruction(t *testing.T) {
	dir := t.TempDir()
	dbPath := writeForeignDB(t, dir)

	// Remove any WAL/SHM left by the seed so we can assert the lazy plugin does
	// not re-open the DB during construction.
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	p, err := New(dbPath, WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New() against a foreign DB must not fail at construction (lazy): %v", err)
	}
	defer func() { _ = p.Close() }()

	// The store must be the lazy proxy and must not have opened the DB yet.
	if _, ok := p.store.(*lazyStore); !ok {
		t.Fatalf("plugin store is %T, want *lazyStore", p.store)
	}

	if _, err := os.Stat(dbPath + "-wal"); err == nil {
		t.Error("DB WAL sidecar exists after construction; the lazy store opened the DB eagerly")
	}
}

// TestLazyStore_ForeignDB_FirstCallReturnsClearError is the Bug A/B seam: the
// FIRST storage call on a foreign DB resolves the store and returns the clear
// incompatible-DB error, never a raw SQLite error.
func TestLazyStore_ForeignDB_FirstCallReturnsClearError(t *testing.T) {
	dir := t.TempDir()
	dbPath := writeForeignDB(t, dir)

	p, err := New(dbPath, WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	defer func() { _ = p.Close() }()

	_, err = p.store.ListProjects(context.Background(), storage.ProjectFilter{})
	if err == nil {
		t.Fatal("first storage call on a foreign DB returned no error; want incompatible-DB error")
	}

	var incompat *sqlite.IncompatibleDatabaseError
	if !errors.As(err, &incompat) {
		t.Fatalf("first storage call error is not *IncompatibleDatabaseError: %v", err)
	}
	if strings.Contains(err.Error(), "has no column named from_status") {
		t.Errorf("first storage call leaked the raw SQLite column error: %v", err)
	}
}

// TestLazyStore_HealthyDB_OpensAndWorks confirms the happy path: a healthy DB
// resolves and serves a storage call end-to-end through the lazy proxy.
func TestLazyStore_HealthyDB_OpensAndWorks(t *testing.T) {
	dir, dbPath := initializedLazyStoreProject(t)

	p, err := New(dbPath, WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	defer func() { _ = p.Close() }()

	if _, err := p.store.ListProjects(context.Background(), storage.ProjectFilter{}); err != nil {
		t.Fatalf("ListProjects on a healthy lazy store failed: %v", err)
	}
	if db, err := p.store.(*lazyStore).SQLiteDB(); err != nil || db == nil {
		t.Fatalf("lazy store did not expose its opened pool: %v", err)
	}

	// The SQLite handle must also resolve through the lazy proxy. After the
	// storage-containment work the *sql.DB no longer escapes the plugin
	// boundary; the DaemonCapabilities factories are the public path that
	// exercises the same lazy sqliteDB() resolver. A healthy store yields a
	// non-nil leaser whose underlying handle is usable.
	leaser, err := p.DaemonCapabilities().NewTaskLeaser("worker-1", "", []string{"codex", "engine"})
	if err != nil {
		t.Fatalf("NewTaskLeaser on a healthy lazy store failed: %v", err)
	}
	if leaser == nil {
		t.Fatal("NewTaskLeaser returned a nil leaser for a healthy store")
	}
	// LeaseTask against an empty queue resolves to ErrQueueEmpty, proving the
	// underlying *sql.DB handle is open and queryable (not a nil/closed pool).
	if _, err := leaser.LeaseTask(context.Background()); err != nil && !errors.Is(err, sqlite.ErrQueueEmpty) {
		t.Fatalf("leaser handle is not usable: %v", err)
	}
}

// TestLazyStore_ForeignDB_CapabilityReturnsClearError confirms the worker
// backend's leaser-factory path surfaces the clear incompatible-DB error (not a
// generic "no database handle" message) so the daemon worker can map it to a
// clear STORAGE_INIT_FAILED. The DaemonCapabilities factory resolves through the
// same lazy sqliteDB() path the removed public SQLDB() accessor used.
func TestLazyStore_ForeignDB_CapabilityReturnsClearError(t *testing.T) {
	dir := t.TempDir()
	dbPath := writeForeignDB(t, dir)

	p, err := New(dbPath, WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	defer func() { _ = p.Close() }()

	_, err = p.DaemonCapabilities().NewTaskLeaser("worker-1", "", []string{"codex", "engine"})
	if err == nil {
		t.Fatal("NewTaskLeaser on a foreign DB returned no error; want incompatible-DB error")
	}
	var incompat *sqlite.IncompatibleDatabaseError
	if !errors.As(err, &incompat) {
		t.Fatalf("NewTaskLeaser error is not *IncompatibleDatabaseError: %v", err)
	}
}

// TestLazyStore_ConcurrentResolveAndClose exercises the resolve()/Close() race
// the code review flagged: Close() marking the proxy closed while resolve() is
// concurrently opening the store must not leak a handle or trip the race
// detector. Run with -race to validate the synchronization.
func TestLazyStore_ConcurrentResolveAndClose(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weft.db")
	l := newLazyStore(dbPath, dir, false)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = l.ListProjects(context.Background(), storage.ProjectFilter{})
	}()
	go func() {
		defer wg.Done()
		_ = l.Close()
	}()
	wg.Wait()

	// A second Close must remain a no-op and never panic, regardless of which
	// goroutine won the race.
	if err := l.Close(); err != nil {
		t.Fatalf("second Close returned error: %v", err)
	}
}

// compile-time guard that *sql.DB is referenced (keeps the import honest if the
// SQLDB assertions are edited later).
var _ = (*sql.DB)(nil)
