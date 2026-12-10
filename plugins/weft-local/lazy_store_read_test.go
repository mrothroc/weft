package weftlocal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestLazyStore_ReadDelegatesDoNotOpen(t *testing.T) {
	typ := reflect.TypeOf((*lazyStore)(nil))
	exercised := 0
	for i := 0; i < typ.NumMethod(); i++ {
		name := typ.Method(i).Name
		if !strings.HasPrefix(name, "Get") && !strings.HasPrefix(name, "List") && !strings.HasPrefix(name, "Search") && !strings.HasPrefix(name, "Has") {
			continue
		}
		if name == "GetOrCreateAgent" {
			continue
		}
		exercised++
		t.Run(name, func(t *testing.T) {
			calls := 0
			root, path := initializedLazyStoreProject(t)
			l := &lazyStore{dbPath: path, projectRoot: root, handle: storeinit.NewLazyHandle(func() (storage.Store, error) { calls++; return nil, errors.New("unexpected opener") }, nil)}
			fn := reflect.ValueOf(l).MethodByName(name)
			args := make([]reflect.Value, fn.Type().NumIn())
			for j := range args {
				if j == 0 {
					args[j] = reflect.ValueOf(context.Background())
				} else {
					args[j] = reflect.Zero(fn.Type().In(j))
				}
			}
			fn.Call(args)
			if calls != 0 {
				t.Errorf("absent read %s invoked opener", name)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("absent read %s materialized store: %v", name, err)
			}
		})
	}
	if exercised == 0 {
		t.Fatal("no read delegates exercised")
	}
}

func TestLazyStore_GetOrCreateAgentOpens(t *testing.T) {
	calls := 0
	sentinel := errors.New("opener reached")
	l := &lazyStore{handle: storeinit.NewLazyHandle(func() (storage.Store, error) { calls++; return nil, sentinel }, nil)}
	if _, err := l.GetOrCreateAgent(context.Background(), "probe"); !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("mutation bypassed opener: %v calls=%d", err, calls)
	}
}

func TestLazyStore_ReadWithoutHostDecisionDefersOpenAndMigrate(t *testing.T) {
	for _, route := range []string{"direct", "handler"} {
		t.Run(route, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
			t.Setenv("WEFT_STORE_ABSENT_READS", "1")
			root := t.TempDir()
			path := filepath.Join(root, ".weft", "sdlc.db")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "config.json"), []byte(`{}`), 0600); err != nil {
				t.Fatal(err)
			}
			p, err := New(path, WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Errorf("close plugin: %v", err)
				}
			})
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("boot opened store: %v", err)
			}
			if route == "direct" {
				_, err = p.Store().ListProjects(context.Background(), storage.ProjectFilter{})
			} else {
				_, err = p.HandleRequest(context.Background(), "projects", json.RawMessage(`{"action":"list"}`))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("canonical absence materialized on read: %v", err)
			}
			if _, err := p.store.(*lazyStore).resolve(); err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{path, path + "-wal"} {
				if _, err := os.Stat(file); err != nil {
					t.Fatalf("canonical write open did not initialize and migrate: %v", err)
				}
			}
			db := p.Store().(interface{ DB() *sql.DB }).DB()
			var version int
			if err := db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != sqlite.SchemaVersion {
				t.Fatalf("schema version %d: %v", version, err)
			}
			for _, table := range []string{"projects", "tasks", migrations.LedgerTableName()} {
				var count int
				if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&count); err != nil || count != 1 {
					t.Fatalf("required table %s count=%d: %v", table, count, err)
				}
			}
			names, err := migrations.AppliedStepNames(db)
			if err != nil || len(names) != len(migrations.Steps) {
				t.Fatalf("migration ledger=%v: %v", names, err)
			}
		})
	}
}

func TestLazyStore_RefusalThenWrite(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "selected.db")
	p, err := New(path, WithProjectRoot(root), WithStoreReadRefusal("selected store absent; canonical store elsewhere"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("close plugin: %v", err)
		}
	})
	_, err = p.HandleRequest(context.Background(), "projects", json.RawMessage(`{"action":"list"}`))
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "STORE_READ_REFUSED" || !strings.Contains(pe.Message, "canonical store elsewhere") {
		t.Fatalf("wire refusal lost: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("refusal created store: %v", err)
	}
	if _, err := p.HandleRequest(t.Context(), "projects", json.RawMessage(`{"action":"report_unassigned","dry_run":true}`)); !errors.As(err, &pe) || pe.Code != "STORE_READ_REFUSED" || !strings.Contains(pe.Message, "canonical store elsewhere") {
		t.Fatalf("dry-run report used alternate creation authority: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dry-run report created the alternate store: %v", err)
	}
	if _, err := p.HandleRequest(context.Background(), "projects", json.RawMessage(`{"action":"create","name":"after-refusal"}`)); err != nil {
		t.Fatalf("write refused: %v", err)
	}
	result, err := p.HandleRequest(context.Background(), "projects", json.RawMessage(`{"action":"list"}`))
	if err != nil || !strings.Contains(string(result), "after-refusal") {
		t.Fatalf("cached refusal: %v %s", err, result)
	}
}

func TestPlugin_WritePreparatoryReadUsesWriteAccess(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "write.db")
	p, err := New(path, WithProjectRoot(root), WithStoreReadRefusal("host refusal"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("close plugin: %v", err)
		}
	})
	p.RegisterHandler("projects", "create", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		_, err := p.store.GetProject(ctx, "missing")
		return nil, err
	})
	_, err = p.HandleRequest(context.Background(), "projects", json.RawMessage(`{"action":"create","name":"write"}`))
	if !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("tool write preparatory read used refusal posture: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("tool write pre-read did not create selected store: %v", err)
	}
}

func initializedLazyStoreProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	return root, initializeLazyStoreRoot(t, root)
}

func initializeLazyStoreRoot(t *testing.T, root string) string {
	t.Helper()
	state := filepath.Join(root, ".weft")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(state, "config.json")
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(state, "sdlc.db")
}
