package embeddedstorage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestLazySQLiteStorage_ProtocolTransientRecovery(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "parent")
	path := filepath.Join(blocker, "sdlc.db")
	if err := os.WriteFile(blocker, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	caps := capability.New()
	var notifications atomic.Int32
	caps.OnChange(func() { notifications.Add(1) })
	reg := charRegistrar{}
	l, err := RegisterLazySQLiteStorage(reg, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	_, err = reg["storage/list"](context.Background(), json.RawMessage(`{"entity":"projects"}`))
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "STORAGE_INIT_FAILED" {
		t.Fatalf("transient entity error = %v", err)
	}
	_, err = reg["storage/"+StorageMethodPing](context.Background(), nil)
	if !errors.As(err, &pe) || pe.Code != ProtocolCodeInternal {
		t.Fatalf("transient readiness error = %v", err)
	}
	if caps.Has("storage:local") || notifications.Load() != 0 {
		t.Fatal("failed attempts advertised readiness")
	}
	if err = os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	seed, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = reg["storage/"+StorageMethodPing](context.Background(), nil); err != nil {
		t.Fatalf("ping did not retry: %v", err)
	}
	if _, err = reg["storage/list"](context.Background(), json.RawMessage(`{"entity":"projects"}`)); err != nil {
		t.Fatalf("entity recovery: %v", err)
	}
	db, err := l.SQLiteDB()
	if err != nil {
		t.Fatal(err)
	}
	charEmbeddedLedger(t, db)
	if notifications.Load() != 1 || l.dispatcher == nil {
		t.Fatalf("recovery notifications = %d", notifications.Load())
	}
}

func TestLazySQLiteStorage_ConcurrentProtocolFirstUse(t *testing.T) {
	root, path := embeddedStoreProject(t)
	reg := charRegistrar{}
	caps := capability.New()
	var notifications atomic.Int32
	caps.OnChange(func() { notifications.Add(1) })
	l, err := RegisterLazySQLiteStorage(reg, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	const n = 18
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	errs := make([]error, n)
	dbs := make([]*sql.DB, n)
	for i := range errs {
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start
			switch i % 3 {
			case 0:
				dbs[i], errs[i] = l.SQLiteDB()
			case 1:
				_, errs[i] = reg["storage/"+StorageMethodPing](context.Background(), nil)
			case 2:
				_, errs[i] = reg["storage/list"](context.Background(), json.RawMessage(`{"entity":"projects"}`))
			}
		}(i)
	}
	ready.Wait()
	close(start)
	done.Wait()
	db, err := l.SQLiteDB()
	if err != nil {
		t.Fatal(err)
	}
	charEmbeddedLedger(t, db)
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if i%3 == 0 && dbs[i] != db {
			t.Fatal("first access shared different pools")
		}
	}
	if notifications.Load() != 1 || l.dispatcher == nil {
		t.Fatalf("initialization notifications = %d", notifications.Load())
	}
}

type embeddedCountedStore struct {
	storage.Store
	db     *sql.DB
	closes atomic.Int32
}

func (s *embeddedCountedStore) DB() *sql.DB { return s.db }

func (s *embeddedCountedStore) Close() error { s.closes.Add(1); return s.Store.Close() }

func TestLazySQLiteStorage_CloseDuringFirstAccess(t *testing.T) {
	root := t.TempDir()
	s, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	counted := &embeddedCountedStore{Store: s, db: s.(interface{ DB() *sql.DB }).DB()}
	entered, release := make(chan struct{}), make(chan struct{})
	l := &LazySQLiteStorage{handle: storeinit.NewLazyHandle(func() (storage.Store, error) { close(entered); <-release; return counted, nil }, nil)}
	resolved, closed := make(chan struct{}), make(chan struct{})
	var resolveErr, closeErr error
	go func() { _, resolveErr = l.SQLiteDB(); close(resolved) }()
	<-entered
	go func() { closeErr = l.Close(); close(closed) }()
	close(release)
	<-resolved
	<-closed
	if resolveErr != nil || closeErr != nil || counted.closes.Load() != 1 {
		t.Fatalf("close during resolution: %v %v count=%d", resolveErr, closeErr, counted.closes.Load())
	}
	if _, err = l.SQLiteDB(); !errors.Is(err, storeinit.ErrClosed) {
		t.Fatalf("closed direct resolution: %v", err)
	}
	charEmbeddedClose(t, l)
	if counted.closes.Load() != 1 {
		t.Fatal("repeated Close reached pool")
	}
}

type rejectingStorageRegistrar struct{ err error }

func (r rejectingStorageRegistrar) RegisterHandler(string, string, HandlerFunc) error { return r.err }

func TestLazySQLiteStorage_RegistrationFailureStaysLazy(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing", "sdlc.db")
	rejected := errors.New("registration rejected")
	caps := capability.New()
	l, err := RegisterLazySQLiteStorage(rejectingStorageRegistrar{err: rejected}, path, root, false, caps)
	if l != nil || err != rejected {
		t.Fatalf("registration failure = %v %v", l, err)
	}
	charEmbeddedAbsent(t, filepath.Dir(path))
	if caps.Has("storage:local") {
		t.Fatal("rejected registration advertised storage")
	}
}

func TestLazySQLiteStorage_NewerSchemaFatalLatch(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	seed, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = seed.DB().Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, sqlite.SchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	charEmbeddedClose(t, seed)
	reg := charRegistrar{}
	l, err := RegisterLazySQLiteStorage(reg, path, root, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	_, original := l.SQLiteDB()
	var mismatch *sqlite.SchemaVersionMismatchError
	if !errors.As(original, &mismatch) {
		t.Fatalf("newer schema error = %v", original)
	}
	repair, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repair.Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, sqlite.SchemaVersion); err != nil {
		t.Fatal(err)
	}
	charEmbeddedClose(t, repair)
	if _, err = l.SQLiteDB(); err != original {
		t.Fatalf("typed error not latched: %v", err)
	}
	_, err = reg["storage/list"](context.Background(), json.RawMessage(`{"entity":"projects"}`))
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "STORAGE_INIT_FAILED" || !strings.Contains(pe.Message, original.Error()) {
		t.Fatalf("fatal protocol error = %v", err)
	}
}

func TestOpenSQLiteStoreReadOnly_SchemaMismatchDoesNotMigrate(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	seed, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = seed.DB().Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, sqlite.SchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	charEmbeddedClose(t, seed)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = OpenSQLiteStoreReadOnly(path)
	var mismatch *sqlite.SchemaVersionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("read-only mismatch = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("read-only mismatch changed DB: %v", err)
	}
	charEmbeddedAbsent(t, path+"-wal")
	charEmbeddedAbsent(t, path+"-shm")
}
