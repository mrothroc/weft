package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	migrations "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func charPluginClose(t *testing.T, closer interface{ Close() error }) {
	t.Helper()
	if err := closer.Close(); err != nil {
		t.Errorf("close characterization store: %v", err)
	}
}

func charPluginLedger(t *testing.T, db *sql.DB) {
	t.Helper()
	var version int
	if err := db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != sqlite.SchemaVersion {
		t.Fatalf("schema version = %d, error %v", version, err)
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
		t.Fatalf("cohabitation ledger has %v, want all steps", names)
	}
	for _, step := range migrations.Steps {
		if !seen[step.Name] {
			t.Fatalf("missing cohabitation step %s", step.Name)
		}
	}
}

func TestStoreLifecycleCharacterization_PluginLazy_OpenAndMigrate(t *testing.T) {
	for _, viaPlugin := range []bool{false, true} {
		t.Run(fmt.Sprint(viaPlugin), func(t *testing.T) {
			root, path := initializedLazyStoreProject(t)
			var l *lazyStore
			if viaPlugin {
				p, err := New(path, WithProjectRoot(root))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { charPluginClose(t, p) })
				l = p.store.(*lazyStore)
			} else {
				l = newLazyStore(path, root, false)
				t.Cleanup(func() { charPluginClose(t, l) })
			}
			for _, name := range []string{path, path + "-wal", path + "-shm"} {
				if _, err := os.Stat(name); !os.IsNotExist(err) {
					t.Fatalf("construction touched %s: %v", name, err)
				}
			}
			if _, err := l.ListProjects(context.Background(), storage.ProjectFilter{}); err != nil {
				t.Fatal(err)
			}
			db, err := l.SQLiteDB()
			if err != nil {
				t.Fatal(err)
			}
			charPluginLedger(t, db)
			if _, err = db.Exec(`DELETE FROM _weft_plugin_weft_local_migrations WHERE name=?`, migrations.Steps[0].Name); err != nil {
				t.Fatal(err)
			}
			again, err := l.SQLiteDB()
			if err != nil || again != db {
				t.Fatalf("warm handle changed: %v", err)
			}
			if _, err = l.ListProjects(context.Background(), storage.ProjectFilter{}); err != nil {
				t.Fatal(err)
			}
			names, err := migrations.AppliedStepNames(db)
			if err != nil || len(names) != len(migrations.Steps)-1 {
				t.Fatalf("warm call replayed migrations: %v, %v", names, err)
			}
		})
	}
}

func TestStoreLifecycleCharacterization_PluginLazy_TransientRecovery(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "parent")
	if err := os.WriteFile(blocker, []byte("block"), 0600); err != nil {
		t.Fatal(err)
	}
	l := newLazyStore(filepath.Join(blocker, "sdlc.db"), root, false)
	t.Cleanup(func() { charPluginClose(t, l) })
	if _, err := l.SQLiteDB(); err == nil {
		t.Fatal("blocked parent unexpectedly opened")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	seed, err := sqlite.New(filepath.Join(blocker, "sdlc.db"), root, false)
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
	charPluginLedger(t, db)
	injected := newLazyStore(filepath.Join(t.TempDir(), "injected.db"), root, false)
	calls := 0
	transient := errors.New("transient open failure")
	opened := &fakeOpenedStore{}
	injected.handle = storeinit.NewLazyHandle(func() (storage.Store, error) {
		calls++
		if calls == 1 {
			return nil, transient
		}
		return opened, nil
	}, nil)
	t.Cleanup(func() { charPluginClose(t, injected) })
	if _, err := injected.resolve(); err != transient {
		t.Fatalf("first error = %v", err)
	}
	if got, err := injected.resolve(); err != nil || got != opened || calls != 2 {
		t.Fatalf("retry: store %v error %v calls %d", got, err, calls)
	}
}

func TestStoreLifecycleCharacterization_PluginLazy_MigrationFailure(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	seed, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = seed.DB().Exec(`CREATE TABLE _weft_plugin_weft_local_migrations (broken TEXT)`); err != nil {
		t.Fatal(err)
	}
	charPluginClose(t, seed)
	l := newLazyStore(path, root, false)
	t.Cleanup(func() { charPluginClose(t, l) })
	if _, err = l.SQLiteDB(); err == nil || !strings.Contains(err.Error(), "plugin cohabitation migrations:") {
		t.Fatalf("migration error = %v", err)
	}
	repair, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repair.DB().Exec(`DROP TABLE _weft_plugin_weft_local_migrations`); err != nil {
		t.Fatal(err)
	}
	charPluginClose(t, repair)
	db, err := l.SQLiteDB()
	if err != nil {
		t.Fatalf("repaired migration did not retry: %v", err)
	}
	charPluginLedger(t, db)
}

func TestStoreLifecycleCharacterization_PluginLazy_FatalLatch(t *testing.T) {
	for _, fatal := range []error{&sqlite.IncompatibleDatabaseError{}, &sqlite.SchemaVersionMismatchError{}} {
		for _, wrapped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%T/wrapped=%t", fatal, wrapped), func(t *testing.T) {
				l := newLazyStore(filepath.Join(t.TempDir(), "sdlc.db"), t.TempDir(), false)
				calls := 0
				original := fatal
				if wrapped {
					original = fmt.Errorf("opening: %w", fatal)
				}
				l.handle = storeinit.NewLazyHandle(func() (storage.Store, error) { calls++; return nil, original }, nil)
				for i := 0; i < 2; i++ {
					_, err := l.resolve()
					if err != original {
						t.Fatalf("fatal identity lost: %v", err)
					}
					var incompatible *sqlite.IncompatibleDatabaseError
					var mismatch *sqlite.SchemaVersionMismatchError
					if !errors.As(err, &incompatible) && !errors.As(err, &mismatch) {
						t.Fatal("fatal type lost")
					}
				}
				if calls != 1 {
					t.Fatalf("fatal opener calls = %d, want 1", calls)
				}
				charPluginClose(t, l)
			})
		}
	}
}

func TestStoreLifecycleCharacterization_PluginLazy_ConcurrentFirstUse(t *testing.T) {
	l := newLazyStore(filepath.Join(t.TempDir(), "sdlc.db"), t.TempDir(), false)
	t.Cleanup(func() { charPluginClose(t, l) })
	opened := &fakeOpenedStore{}
	var calls atomic.Int32
	l.handle = storeinit.NewLazyHandle(func() (storage.Store, error) { calls.Add(1); return opened, nil }, nil)
	const n = 16
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	results := make([]storage.Store, n)
	errs := make([]error, n)
	for i := range results {
		go func(i int) { defer done.Done(); ready.Done(); <-start; results[i], errs[i] = l.resolve() }(i)
	}
	ready.Wait()
	close(start)
	done.Wait()
	for i := range results {
		if errs[i] != nil || results[i] != opened {
			t.Fatalf("caller %d: %v %v", i, results[i], errs[i])
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("successful initializer calls = %d, want 1", calls.Load())
	}
}

func TestStoreLifecycleCharacterization_PluginLazy_CloseBeforeOpen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing", "sdlc.db")
	l := newLazyStore(path, root, false)
	calls := 0
	l.handle = storeinit.NewLazyHandle(func() (storage.Store, error) { calls++; return &fakeOpenedStore{}, nil }, nil)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.SQLiteDB(); !errors.Is(err, errStoreClosed) {
		t.Fatalf("closed access = %v", err)
	}
	if calls != 0 {
		t.Fatalf("closed handle invoked opener %d times", calls)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("Close touched parent: %v", err)
	}
}
