package embeddedstorage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	migrations "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

type charRegistrar map[string]HandlerFunc

func (r charRegistrar) RegisterHandler(component, method string, fn HandlerFunc) error {
	r[component+"/"+method] = fn
	return nil
}

func charEmbeddedClose(t *testing.T, closer interface{ Close() error }) {
	t.Helper()
	if err := closer.Close(); err != nil {
		t.Errorf("close characterization store: %v", err)
	}
}

func charEmbeddedLedger(t *testing.T, db *sql.DB) {
	t.Helper()
	var version int
	if err := db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != sqlite.SchemaVersion {
		t.Fatalf("schema version %d: %v", version, err)
	}
	names, err := migrations.AppliedStepNames(db)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, name := range names {
		seen[name] = true
	}
	if len(names) != len(migrations.Steps) {
		t.Fatalf("cohabitation ledger = %v, want all steps", names)
	}
	for _, step := range migrations.Steps {
		if !seen[step.Name] {
			t.Fatalf("missing cohabitation step %s", step.Name)
		}
	}
}

func charEmbeddedAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unexpected filesystem touch %s: %v", path, err)
	}
}

func charEmbeddedSeedBroken(t *testing.T, path, root string) {
	t.Helper()
	s, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, s)
	if _, err = s.DB().Exec(`CREATE TABLE _weft_plugin_weft_local_migrations (broken TEXT)`); err != nil {
		t.Fatal(err)
	}
}

func charEmbeddedRepair(t *testing.T, path, root string) {
	t.Helper()
	s, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, s)
	if _, err = s.DB().Exec(`DROP TABLE _weft_plugin_weft_local_migrations`); err != nil {
		t.Fatal(err)
	}
}

func charEagerOpen(path, root string, registered bool) (*sql.DB, io.Closer, *EmbeddedTransport, error) {
	transport := NewEmbeddedTransport()
	if registered {
		s, err := OpenAndRegisterSQLiteStorage(transport, path, root, false)
		if err != nil {
			return nil, nil, transport, err
		}
		return s.(interface{ DB() *sql.DB }).DB(), s, transport, nil
	}
	s, err := OpenSQLiteStore(path, root, false)
	if err != nil {
		return nil, nil, transport, err
	}
	return s.(interface{ DB() *sql.DB }).DB(), s, transport, nil
}

func TestStoreLifecycleCharacterization_EmbeddedLazy_OpenAndMigrate(t *testing.T) {
	for _, first := range []string{"ping", "entity", "SQLiteDB"} {
		t.Run(first, func(t *testing.T) {
			root, path := embeddedStoreProject(t)
			reg := charRegistrar{}
			caps := capability.New()
			var changes atomic.Int32
			caps.OnChange(func() { changes.Add(1) })
			l, err := RegisterLazySQLiteStorage(reg, path, root, false, caps)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { charEmbeddedClose(t, l) })
			got := map[string]bool{}
			for method := range reg {
				got[method] = true
			}
			assertStringSetsEqual(t, "catalog", expectedStorageRegistrations(), "lazy", got)
			for _, p := range []string{path, path + "-wal", path + "-shm"} {
				charEmbeddedAbsent(t, p)
			}
			if caps.Has("storage:local") || l.dispatcher != nil {
				t.Fatal("registration initialized storage")
			}
			switch first {
			case "ping":
				_, err = reg["storage/"+StorageMethodPing](context.Background(), nil)
			case "entity":
				_, err = reg["storage/list"](context.Background(), json.RawMessage(`{"entity":"projects"}`))
			case "SQLiteDB":
				_, err = l.SQLiteDB()
			}
			if err != nil {
				t.Fatal(err)
			}
			db, err := l.SQLiteDB()
			if err != nil {
				t.Fatal(err)
			}
			charEmbeddedLedger(t, db)
			if l.dispatcher == nil || !caps.Has("storage:local") || changes.Load() != 1 {
				t.Fatalf("success setup: dispatcher %v capability %t notifications %d", l.dispatcher, caps.Has("storage:local"), changes.Load())
			}
			if _, err = db.Exec(`DELETE FROM _weft_plugin_weft_local_migrations WHERE name=?`, migrations.Steps[0].Name); err != nil {
				t.Fatal(err)
			}
			again, err := l.SQLiteDB()
			if err != nil || again != db {
				t.Fatalf("warm handle changed: %v", err)
			}
			if _, err = reg["storage/list"](context.Background(), json.RawMessage(`{"entity":"projects"}`)); err != nil {
				t.Fatal(err)
			}
			names, err := migrations.AppliedStepNames(db)
			if err != nil || len(names) != len(migrations.Steps)-1 || changes.Load() != 1 {
				t.Fatalf("warm call replayed setup: %v %v notifications %d", names, err, changes.Load())
			}
		})
	}
}

func TestStoreLifecycleCharacterization_EagerOpeners_OpenAndMigrate(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprint(registered), func(t *testing.T) {
			root, path := embeddedStoreProject(t)
			charEmbeddedAbsent(t, path)
			db, closer, transport, err := charEagerOpen(path, root, registered)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { charEmbeddedClose(t, closer) })
			charEmbeddedLedger(t, db)
			if _, err = os.Stat(path); err != nil {
				t.Fatal(err)
			}
			if registered {
				if _, err = transport.Send(context.Background(), &Request{Component: "storage", Method: "list", Params: json.RawMessage(`{"entity":"projects"}`)}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = db.Exec(`DELETE FROM _weft_plugin_weft_local_migrations WHERE name=?`, migrations.Steps[0].Name); err != nil {
				t.Fatal(err)
			}
			if err = closer.Close(); err != nil {
				t.Fatal(err)
			}
			db, closer, _, err = charEagerOpen(path, root, registered)
			if err != nil {
				t.Fatal(err)
			}
			charEmbeddedLedger(t, db)
			const n = 4
			start := make(chan struct{})
			var ready, done sync.WaitGroup
			ready.Add(n)
			done.Add(n)
			dbs := make([]*sql.DB, n)
			closers := make([]io.Closer, n)
			errs := make([]error, n)
			paths, roots := make([]string, n), make([]string, n)
			for i := range paths {
				roots[i], paths[i] = embeddedStoreProject(t)
			}
			for i := range paths {
				go func(i int) {
					defer done.Done()
					ready.Done()
					<-start
					dbs[i], closers[i], _, errs[i] = charEagerOpen(paths[i], roots[i], registered)
				}(i)
			}
			ready.Wait()
			close(start)
			done.Wait()
			for i := range paths {
				if closers[i] != nil {
					defer charEmbeddedClose(t, closers[i])
				}
				if errs[i] != nil {
					t.Fatal(errs[i])
				}
				charEmbeddedLedger(t, dbs[i])
				for j := 0; j < i; j++ {
					if dbs[i] == dbs[j] {
						t.Fatal("independent eager invocations shared pool")
					}
				}
			}
		})
	}
}

func TestStoreLifecycleCharacterization_ReadOnly_MissingDirectoryAndNoMigrations(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing", "sdlc.db")
	if _, err := OpenSQLiteStoreReadOnly(missing); err == nil {
		t.Fatal("read-only created missing database")
	}
	charEmbeddedAbsent(t, filepath.Dir(missing))
	path := filepath.Join(root, "sdlc.db")
	seed, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = seed.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenSQLiteStoreReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	db := s.(interface{ DB() *sql.DB }).DB()
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='_weft_plugin_weft_local_migrations'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("read-only ran cohabitation: count %d error %v", count, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("read-only changed database: %v", err)
	}
	charEmbeddedAbsent(t, path+"-wal")
	charEmbeddedAbsent(t, path+"-shm")
}

func TestStoreLifecycleCharacterization_EmbeddedLazy_TransientLatch(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "parent")
	path := filepath.Join(blocker, "sdlc.db")
	if err := os.WriteFile(blocker, []byte("block"), 0600); err != nil {
		t.Fatal(err)
	}
	caps := capability.New()
	l, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	_, original := l.SQLiteDB()
	if original == nil {
		t.Fatal("blocked parent opened")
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
	db, err := l.SQLiteDB()
	if err != nil {
		t.Fatalf("repaired parent did not retry: %v", err)
	}
	charEmbeddedLedger(t, db)
	if !caps.Has("storage:local") || l.dispatcher == nil {
		t.Fatal("recovered open did not publish setup")
	}

	fresh, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, fresh)
	db, err = fresh.SQLiteDB()
	if err != nil {
		t.Fatal(err)
	}
	charEmbeddedLedger(t, db)
}

func TestStoreLifecycleCharacterization_EmbeddedAndEager_MigrationFailure(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("eager/%t", registered), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "sdlc.db")
			charEmbeddedSeedBroken(t, path, root)
			if _, _, _, err := charEagerOpen(path, root, registered); err == nil || !strings.Contains(err.Error(), "plugin cohabitation migrations:") {
				t.Fatalf("migration error = %v", err)
			}
			charEmbeddedRepair(t, path, root)
			db, closer, _, err := charEagerOpen(path, root, registered)
			if err != nil {
				t.Fatal(err)
			}
			defer charEmbeddedClose(t, closer)
			charEmbeddedLedger(t, db)
		})
	}
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	charEmbeddedSeedBroken(t, path, root)
	caps := capability.New()
	l, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	_, original := l.SQLiteDB()
	if original == nil || !strings.Contains(original.Error(), "plugin cohabitation migrations:") {
		t.Fatalf("migration error = %v", original)
	}
	if l.dispatcher != nil || caps.Has("storage:local") {
		t.Fatal("migration failure published setup")
	}
	charEmbeddedRepair(t, path, root)
	db, err := l.SQLiteDB()
	if err != nil {
		t.Fatalf("repaired migration did not retry: %v", err)
	}
	charEmbeddedLedger(t, db)
	if l.dispatcher == nil || !caps.Has("storage:local") {
		t.Fatal("migration recovery did not publish setup")
	}

	fresh, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, fresh)
	db, err = fresh.SQLiteDB()
	if err != nil {
		t.Fatal(err)
	}
	charEmbeddedLedger(t, db)
}

func TestStoreLifecycleCharacterization_EmbeddedLazy_FatalLatch(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	seed, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = seed.DB().Exec(`ALTER TABLE task_status_log RENAME COLUMN from_status TO old_status`); err != nil {
		t.Fatal(err)
	}
	charEmbeddedClose(t, seed)
	l, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	_, original := l.SQLiteDB()
	var incompatible *sqlite.IncompatibleDatabaseError
	if !errors.As(original, &incompatible) {
		t.Fatalf("foreign lineage error = %v", original)
	}
	repair, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repair.Exec(`ALTER TABLE task_status_log RENAME COLUMN old_status TO from_status`); err != nil {
		t.Fatal(err)
	}
	charEmbeddedClose(t, repair)
	if _, err = l.SQLiteDB(); err != original {
		t.Fatalf("fatal latch lost after repair: %v", err)
	}
	fresh, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, fresh)
	db, err := fresh.SQLiteDB()
	if err != nil {
		t.Fatal(err)
	}
	charEmbeddedLedger(t, db)
}

func TestStoreLifecycleCharacterization_EmbeddedLazy_ConcurrentFirstUse(t *testing.T) {
	root, path := embeddedStoreProject(t)
	caps := capability.New()
	var changes atomic.Int32
	caps.OnChange(func() { changes.Add(1) })
	l, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	const n = 16
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	dbs := make([]*sql.DB, n)
	errs := make([]error, n)
	for i := range dbs {
		go func(i int) { defer done.Done(); ready.Done(); <-start; dbs[i], errs[i] = l.SQLiteDB() }(i)
	}
	ready.Wait()
	close(start)
	done.Wait()
	for i := range dbs {
		if errs[i] != nil || dbs[i] != dbs[0] {
			t.Fatalf("caller %d: %v %v", i, dbs[i], errs[i])
		}
	}
	charEmbeddedLedger(t, dbs[0])
	if l.dispatcher == nil || changes.Load() != 1 || !caps.Has("storage:local") {
		t.Fatalf("published initialization count = %d", changes.Load())
	}
}

func TestStoreLifecycleCharacterization_EmbeddedLazy_CloseBeforeOpen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing", "sdlc.db")
	caps := capability.New()
	l, err := RegisterLazySQLiteStorage(charRegistrar{}, path, root, false, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	charEmbeddedAbsent(t, filepath.Dir(path))
	if caps.Has("storage:local") {
		t.Fatal("Close registered capability")
	}
	if db, err := l.SQLiteDB(); db != nil || !errors.Is(err, storeinit.ErrClosed) {
		t.Fatalf("close-before-open resolution = %v, %v", db, err)
	}
	charEmbeddedAbsent(t, path)
	charEmbeddedAbsent(t, filepath.Dir(path))
	if caps.Has("storage:local") {
		t.Fatal("closed handle registered capability")
	}
}

func TestStoreLifecycleCharacterization_EmbeddedLazy_CloseAfterOpen(t *testing.T) {
	root, path := embeddedStoreProject(t)
	reg := charRegistrar{}
	l, err := RegisterLazySQLiteStorage(reg, path, root, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer charEmbeddedClose(t, l)
	db, err := l.SQLiteDB()
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	if err = db.Ping(); err == nil {
		t.Fatal("underlying SQL pool remained open")
	}
	if again, err := l.SQLiteDB(); again != nil || !errors.Is(err, storeinit.ErrClosed) {
		t.Fatalf("closed DB resolution = %v, %v", again, err)
	}
	_, err = reg["storage/"+StorageMethodPing](context.Background(), nil)
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != ProtocolCodeInternal || !strings.Contains(pe.Message, storeinit.ErrClosed.Error()) {
		t.Fatalf("closed ping error = %v", err)
	}
	_, err = reg["storage/list"](context.Background(), json.RawMessage(`{"entity":"projects"}`))
	if !errors.As(err, &pe) || pe.Code != "STORAGE_INIT_FAILED" || !strings.Contains(pe.Message, storeinit.ErrClosed.Error()) {
		t.Fatalf("closed entity error = %v", err)
	}
}
