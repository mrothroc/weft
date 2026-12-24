package pluginserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"

	_ "modernc.org/sqlite"
)

// TestLazyCostBackend_RetriesTransientError pins AJ finding 6 at the cost
// bridge: lazyCostBackend.resolve must NOT latch a transient build failure.
// newCostBackend fails when the inner lazyStore's open failed transiently
// (e.g. SQLITE_BUSY). Its own sync.Once used to re-latch that transient failure
// for the process lifetime, so a single lock contention permanently poisoned
// costs_summary.
//
// The cost bridge latches ONLY success: the inner lazyStore owns fatal
// classification and re-returns a latched fatal cheaply, so there is nothing
// for this layer to latch on the error path.
func TestLazyCostBackend_RetriesTransientError(t *testing.T) {
	t.Parallel()
	l := &lazyCostBackend{}
	var calls atomic.Int32
	l.build = func(context.Context) (*costBackend, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("database is locked")
		}
		return &costBackend{}, nil
	}

	if _, err := l.resolve(); err == nil {
		t.Fatal("first resolve returned no error; want the injected transient failure")
	}
	if calls.Load() != 1 {
		t.Fatalf("build calls after first resolve = %d, want 1", calls.Load())
	}

	b, err := l.resolve()
	if err != nil {
		t.Fatalf("second resolve returned a latched transient error: %v", err)
	}
	if b == nil {
		t.Fatal("second resolve returned a nil backend after a successful build")
	}
	if calls.Load() != 2 {
		t.Fatalf("build calls after second resolve = %d, want 2 (transient must retry)", calls.Load())
	}
}

// TestLazyCostBackend_LatchesSuccessAndDoesNotRebuild pins the success half of
// the bridge's latch: once build succeeds, later resolves reuse that backend
// and never re-enter build, even though the inner lazyStore already caches the
// opened store. Removing this latch makes every request reconstruct the cost
// backend over the same cached store; the build-call and identity assertions
// fail on that mutation (watched in the task evidence).
func TestLazyCostBackend_LatchesSuccessAndDoesNotRebuild(t *testing.T) {
	t.Parallel()
	l := &lazyCostBackend{}
	var calls atomic.Int32
	l.build = func(context.Context) (*costBackend, error) {
		calls.Add(1)
		return &costBackend{}, nil
	}

	first, err := l.resolve()
	if err != nil || first == nil {
		t.Fatalf("first resolve = %v, %v; want a constructed backend", first, err)
	}
	for i := 0; i < 3; i++ {
		again, err := l.resolve()
		if err != nil {
			t.Fatalf("resolve %d after success returned error: %v", i+2, err)
		}
		if again != first {
			t.Fatalf("resolve %d after success returned a new backend; the success latch must reuse the built instance", i+2)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("build calls after repeated successful resolves = %d, want 1 (the success latch must not re-invoke build)", calls.Load())
	}
}

// TestLazyCostBackend_CloseBeforeOpen pins terminal closure over the bridge:
// closing the plugin's lazy store before the first costs_summary leaves the
// store uncreated, and every later resolution returns STORAGE_INIT_FAILED
// rather than opening or resurrecting storage.
func TestLazyCostBackend_CloseBeforeOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weft.db")
	plugin, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	if err := plugin.Close(); err != nil {
		t.Fatalf("close plugin before open: %v", err)
	}

	registry := NewRegistry()
	RegisterDaemonCostHandlers(registry, plugin)
	for attempt := 1; attempt <= 2; attempt++ {
		_, err := registry.HandleRequest(context.Background(), "req-closed", hostproto.ComponentDaemon, hostproto.MethodCostsSummary, json.RawMessage(`{"group_by":"executor"}`))
		if err == nil {
			t.Fatalf("costs_summary attempt %d after close returned no error; want STORAGE_INIT_FAILED", attempt)
		}
		var protoErr *transport.ProtocolError
		if !errors.As(err, &protoErr) {
			t.Fatalf("costs_summary attempt %d error is not *transport.ProtocolError: %v", attempt, err)
		}
		if protoErr.Code != hostproto.CodeStorageInitFailed {
			t.Fatalf("costs_summary attempt %d code = %q, want %s (%v)", attempt, protoErr.Code, hostproto.CodeStorageInitFailed, err)
		}
		if !strings.Contains(protoErr.Message, "closed") {
			t.Fatalf("costs_summary attempt %d message %q does not name terminal closure", attempt, protoErr.Message)
		}
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("closed-before-open cost backend created the store: %v", err)
	}
}

// TestLazyCostBackend_DoesNotLatchFailure pins the layering: this bridge must
// NOT latch a failed build. The inner lazyStore owns fatal-vs-transient
// classification — it retries a transient failure and re-returns a latched
// fatal one cheaply — so re-invoking build() after a failure is both the
// recovery path for a transient fault and near-free for a fatal one. Latching
// here (the old sync.Once) re-latched a transient SQLITE_BUSY for the process
// lifetime, which is the defect this change fixes.
func TestLazyCostBackend_DoesNotLatchFailure(t *testing.T) {
	t.Parallel()
	l := &lazyCostBackend{}
	var calls atomic.Int32
	l.build = func(context.Context) (*costBackend, error) {
		calls.Add(1)
		return nil, &sqlite.IncompatibleDatabaseError{Path: "weft.db"}
	}

	for i := 0; i < 3; i++ {
		_, err := l.resolve()
		if err == nil {
			t.Fatalf("resolve call %d returned no error; want the fatal incompatible-DB error", i+1)
		}
		var incompat *sqlite.IncompatibleDatabaseError
		if !errors.As(err, &incompat) {
			t.Fatalf("resolve call %d error is not *IncompatibleDatabaseError: %v", i+1, err)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("build calls = %d, want 3 (the cost bridge must not latch a failure)", calls.Load())
	}
}

// TestLazyCostBackend_HandlerSurfacesStorageInitFailed is the end-to-end shape
// at the bridge: a fatal build failure maps to a STORAGE_INIT_FAILED protocol
// error through the registered handler, not a panic or a raw SQLite error.
func TestLazyCostBackend_HandlerSurfacesStorageInitFailed(t *testing.T) {
	t.Parallel()
	l := &lazyCostBackend{}
	l.build = func(context.Context) (*costBackend, error) {
		return nil, &sqlite.IncompatibleDatabaseError{Path: "weft.db", Detail: "missing from_status"}
	}
	_, err := l.handleCostsSummary(t.Context(), nil)
	if err == nil {
		t.Fatal("handleCostsSummary returned no error; want STORAGE_INIT_FAILED")
	}
	var protoErr *transport.ProtocolError
	if !errors.As(err, &protoErr) {
		t.Fatalf("handleCostsSummary error is not *transport.ProtocolError: %v", err)
	}
	if protoErr.Code != "STORAGE_INIT_FAILED" {
		t.Fatalf("handleCostsSummary error code = %q, want STORAGE_INIT_FAILED (%v)", protoErr.Code, err)
	}
}

// TestLazyCostBackend_RecoversFromRealTransientLock is the end-to-end
// regression: with a REAL SQLite lock held by another connection, the first
// costs_summary request fails, and once the lock is released the NEXT request
// succeeds — the transient failure was never latched for the process lifetime.
//
// A real RESERVED lock leaves preliminary reads live but denies the exclusive
// WAL reservation. Only after that real BUSY does the fixture fire the budget.
func TestLazyCostBackend_RecoversFromRealTransientLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weft.db")

	plugin, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := NewRegistry()
	RegisterDaemonCostHandlers(registry, plugin)

	ctx := context.Background()
	params := json.RawMessage(`{"group_by":"executor"}`)

	// Hold a rollback-journal RESERVED write lock for the first request.
	lockDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open lock connection: %v", err)
	}
	defer func() { _ = lockDB.Close() }()
	lockDB.SetMaxOpenConns(1)
	conn, err := lockDB.Conn(ctx)
	if err != nil {
		t.Fatalf("lock connection: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("acquiring reserved lock: %v", err)
	}

	started := time.Now()
	expiry := make(chan struct{})
	var armed, retry bool
	open := execproc.WithTimeoutSource(ctx, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		t.Logf("cost WAL owner=%s duration=%s elapsed=%s", arm.Owner, arm.Duration, time.Since(started))
		switch {
		case arm.Owner == "sqlite-wal-open" && arm.Duration == 5*time.Second && !armed:
			armed = true
			return expiry
		case arm.Owner == "sqlite-wal-retry" && arm.Duration == 10*time.Millisecond && armed && !retry:
			retry = true
			close(expiry)
			return nil
		default:
			t.Errorf("unexpected WAL timer arm: %+v", arm)
			// Fail the oracle and unblock cleanup even if the wrong owner fired.
			fallback := make(chan struct{})
			close(fallback)
			return fallback
		}
	})
	_, err = registry.HandleRequest(open, "req-locked", "daemon", "costs_summary", params)
	var protocol *transport.ProtocolError
	if !armed || !retry || !errors.As(err, &protocol) || protocol.Code != "STORAGE_INIT_FAILED" ||
		!strings.Contains(err.Error(), "locked") || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("costs_summary did not return the real BUSY and WAL expiry: armed=%v retry=%v err=%v", armed, retry, err)
	}
	t.Logf("cost locked request joined elapsed=%s", time.Since(started))

	// Release the lock: the next request must retry the open and succeed.
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatalf("releasing exclusive lock: %v", err)
	}
	_ = conn.Close()
	_ = lockDB.Close()

	recovered, err := registry.HandleRequest(ctx, "req-recovered", "daemon", "costs_summary", params)
	if err != nil {
		t.Fatalf("costs_summary after the lock was released still failed: %v (a transient lock must be retried)", err)
	}
	legacy, err := newCostBackend(plugin)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := decodeCostsSummary(params)
	if err != nil {
		t.Fatal(err)
	}
	original, err := legacy.summarize(ctx, parsed)
	if err != nil || !bytes.Equal(original, recovered) {
		t.Fatalf("legacy cost response=%s, contextual=%s, err=%v", original, recovered, err)
	}
	t.Logf("cost registry retry completed elapsed=%s", time.Since(started))
}
