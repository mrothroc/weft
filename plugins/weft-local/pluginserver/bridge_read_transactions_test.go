package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nativeSQLite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestWorkerReadTransactionsWhileWriterHeld(t *testing.T) {
	for _, method := range []string{hostproto.MethodWorkerRegister, hostproto.MethodWorkerList} {
		t.Run(method, func(t *testing.T) {
			// An unscoped provider has no project to record a liveness
			// pulse for. That advisory write is outside prepareRegistration.
			dbPath := filepath.Join(t.TempDir(), "worker.db")
			p, err := weftlocal.New(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Close() })
			registry := NewRegistry()
			RegisterDaemonWorkerHandlers(registry, p)
			if _, err := callReadCallback(t, t.Context(), registry, hostproto.MethodWorkerRegister, bindingRegisterParams("worker-a", "")); err != nil {
				t.Fatal(err)
			}
			holdReadCallbackWriter(t, dbPath)

			var params any = hostproto.WorkerListParams{IncludeProcessDrains: true}
			if method == hostproto.MethodWorkerRegister {
				params = bindingRegisterParams("worker-b", "")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			start := time.Now()
			raw, err := callReadCallback(t, ctx, registry, method, params)
			if err != nil || ctx.Err() != nil {
				t.Fatalf("%s did not succeed while the writer was held (%s): %v", method, time.Since(start), err)
			}
			if method == hostproto.MethodWorkerRegister {
				var registered coreworker.RegisterResponse
				if err := json.Unmarshal(raw, &registered); err != nil || !registered.Accepted || registered.WorkerID != "worker-b" {
					t.Fatalf("unexpected registration: %s (%v)", raw, err)
				}
			} else {
				list, err := hostproto.DecodeWorkerListResult(raw, true)
				if err != nil || len(list.Workers) != 1 || list.Workers[0].WorkerID != "worker-a" {
					t.Fatalf("unexpected worker list: %s (%v)", raw, err)
				}
			}
		})
	}
}

func holdReadCallbackWriter(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Error(err)
		}
	})
}

// Probe after the real callback succeeds, while its original transaction is
// still active. Keep the underlying error even when ingress redacts it.
type readCallbackProbe struct {
	*sqlite.SQLiteStore
	armed       bool
	skipWriteTx int
	attempts    int
	err         error
}

func (s *readCallbackProbe) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	if s.skipWriteTx > 0 {
		s.skipWriteTx--
		return s.SQLiteStore.WithTx(ctx, fn)
	}
	return s.probe(ctx, s.SQLiteStore.WithTx, fn)
}

func (s *readCallbackProbe) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.probe(ctx, s.SQLiteStore.WithReadTx, fn)
}

func (s *readCallbackProbe) probe(ctx context.Context, open func(context.Context, func(storage.Store) error) error, fn func(storage.Store) error) error {
	if !s.armed {
		return open(ctx, fn)
	}
	s.err = open(ctx, func(tx storage.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		s.attempts++
		_, err := tx.CreateProject(ctx, model.CreateProject{Name: "read callback write probe"})
		if err == nil {
			return errors.New("write probe unexpectedly succeeded; rolling back")
		}
		return err
	})
	return s.err
}

func TestBridgeReadTransactionsRefuseWrites(t *testing.T) {
	for _, method := range []string{daemonproto.MethodTaskAdhocScope, daemonproto.MethodTaskRangePosition, hostproto.MethodWorkerList, hostproto.MethodWorkerRegister} {
		t.Run(method, func(t *testing.T) {
			probe := &readCallbackProbe{}
			var registry *Registry
			var params any
			switch method {
			case daemonproto.MethodTaskAdhocScope, daemonproto.MethodTaskRangePosition:
				f := newCoordFixture(t)
				probe.SQLiteStore = f.store
				p, err := weftlocal.New("", weftlocal.WithStore(probe), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.inputs))
				if err != nil {
					t.Fatal(err)
				}
				registry = NewRegistry()
				if method == daemonproto.MethodTaskAdhocScope {
					registerTaskAdhocHandlers(t, registry, p, f.adapter.Bootstrap, nil)
					// The scope preflight reads the store ID through its own
					// deferred transaction before entering the scope callback.
					probe.skipWriteTx = 1
					params = daemonproto.AdhocScopeParams{Version: 2, TaskRef: f.task, ExpectedScope: f.adapter.Scope.Attachment()}
				} else {
					registry.Register(hostproto.ComponentDaemon, method, taskRangePositionHandler(p, f.root))
					params = daemonproto.TaskRangePositionParams{Version: 1, TaskID: f.task}
				}
			default:
				f := newBindingCharacterizationFixture(t)
				f.b.processDrainDeclared = true
				f.register(t, "worker-a", "")
				probe.SQLiteStore = f.store
				f.b.store = probe
				registry = f.registry
				registry.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerList, f.b.handleWorkerList)
				params = hostproto.WorkerListParams{IncludeProcessDrains: true}
				if method == hostproto.MethodWorkerRegister {
					params = bindingRegisterParams("worker-b", "")
				}
			}
			probe.armed = true
			// Also bounds the range callback: a root-store ID read would
			// block on the connection already held by its transaction.
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			_, err := callReadCallback(t, ctx, registry, method, params)
			var sqliteErr *nativeSQLite.Error
			if err == nil || probe.attempts != 1 || !errors.As(probe.err, &sqliteErr) ||
				!strings.Contains(probe.err.Error(), "storage.ReadTx") || sqliteErr.Code()&0xff != sqlite3.SQLITE_READONLY {
				t.Fatalf("%s: want one SQLite read-only refusal naming storage.ReadTx, got attempts=%d tx=%v handler=%v", method, probe.attempts, probe.err, err)
			}
		})
	}
}

func callReadCallback(t *testing.T, ctx context.Context, registry *Registry, method string, params any) (json.RawMessage, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return registry.HandleRequest(ctx, method, hostproto.ComponentDaemon, method, raw)
}
