package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/storepaths"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestLazyDaemonWorkerBackend_RegistersFreshProjectAfterLockTimeout(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	state := filepath.Join(project, storepaths.DirName)
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	preview, err := storepaths.ProbeProjectStore(state, true)
	if err != nil || preview == nil {
		t.Fatalf("acquire preview guard: %v", err)
	}
	t.Cleanup(func() {
		if preview != nil {
			_ = preview.Close()
		}
	})
	dbPath := filepath.Join(state, storepaths.ProjectDBFileName)
	p, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(project))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	registry := NewRegistry()
	RegisterDaemonWorkerHandlers(registry, p)
	params, err := json.Marshal(bindingRegisterParams("worker-a", project))
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.HandleRequest(t.Context(), "register-blocked", hostproto.ComponentDaemon, hostproto.MethodWorkerRegister, params)
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != hostproto.CodeStorageInitFailed || protocol.ErrorKind() != "project_store_lock_timeout" {
		t.Fatalf("registration returned %v, want named storage timeout", err)
	}
	for _, name := range []string{dbPath, filepath.Join(state, "project-store.lock")} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("registration crossed the preview guard at %q: %v", name, err)
		}
	}
	if err := preview.Close(); err != nil {
		t.Fatal(err)
	}
	preview = nil
	got, err := registry.HandleRequest(t.Context(), "register-retry", hostproto.ComponentDaemon, hostproto.MethodWorkerRegister, params)
	if err != nil {
		t.Fatal(err)
	}
	var registered coreworker.RegisterResponse
	if err := json.Unmarshal(got, &registered); err != nil || !registered.Accepted || registered.WorkerID != "worker-a" {
		t.Fatalf("registration after release: %s, %v", got, err)
	}
}

// TestLazyDaemonWorkerBackend_RetriesTransientError pins the same latching rule
// at the worker bridge that the cost bridge follows: resolve must NOT latch a
// transient build failure. newDaemonWorkerBackend fails when the inner
// lazyStore's open failed transiently (e.g. SQLITE_BUSY); the old sync.Once
// here re-latched that transient failure for the process lifetime, so a single
// lock contention permanently poisoned every worker_* request.
func TestLazyDaemonWorkerBackend_RetriesTransientError(t *testing.T) {
	t.Parallel()
	l := &lazyDaemonWorkerBackend{}
	var calls atomic.Int32
	l.build = func() (*daemonWorkerBackend, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("database is locked")
		}
		return &daemonWorkerBackend{}, nil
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

// TestLazyDaemonWorkerBackend_LatchesSuccessAndDoesNotRebuild pins the success
// half of the bridge's latch: once build succeeds, later resolves reuse that
// backend and never re-enter build, even though the inner lazyStore already
// caches the opened store. Without this latch every request would construct a
// fresh worker backend and discard registration/binding state; the build-call
// and identity assertions fail on that mutation (watched in task evidence).
func TestLazyDaemonWorkerBackend_LatchesSuccessAndDoesNotRebuild(t *testing.T) {
	t.Parallel()
	l := &lazyDaemonWorkerBackend{}
	var calls atomic.Int32
	l.build = func() (*daemonWorkerBackend, error) {
		calls.Add(1)
		return &daemonWorkerBackend{}, nil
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

// TestLazyDaemonWorkerBackend_CloseBeforeOpen pins terminal closure over the
// bridge: closing the plugin's lazy store before the first worker request
// leaves the store uncreated, and every later dispatch returns
// STORAGE_INIT_FAILED instead of opening or resurrecting storage.
func TestLazyDaemonWorkerBackend_CloseBeforeOpen(t *testing.T) {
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
	RegisterDaemonWorkerHandlers(registry, plugin)
	params, err := json.Marshal(bindingRegisterParams("worker-closed", dir))
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		_, err := registry.HandleRequest(context.Background(), "req-closed", hostproto.ComponentDaemon, hostproto.MethodWorkerRegister, params)
		if err == nil {
			t.Fatalf("worker_register attempt %d after close returned no error; want STORAGE_INIT_FAILED", attempt)
		}
		var protoErr *transport.ProtocolError
		if !errors.As(err, &protoErr) {
			t.Fatalf("worker_register attempt %d error is not *transport.ProtocolError: %v", attempt, err)
		}
		if protoErr.Code != hostproto.CodeStorageInitFailed {
			t.Fatalf("worker_register attempt %d code = %q, want %s (%v)", attempt, protoErr.Code, hostproto.CodeStorageInitFailed, err)
		}
		if !strings.Contains(protoErr.Message, "closed") {
			t.Fatalf("worker_register attempt %d message %q does not name terminal closure", attempt, protoErr.Message)
		}
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("closed-before-open worker backend created the store: %v", err)
	}
}

// TestLazyDaemonWorkerBackend_DoesNotLatchFailure pins the layering: this
// bridge must NOT latch a failed build. The inner lazyStore owns
// fatal-vs-transient classification — it retries a transient failure and
// re-returns a latched fatal one cheaply — so re-invoking build() after a
// failure is both the recovery path for a transient fault and near-free for a
// fatal one. Latching here (the old sync.Once) re-latched a transient
// SQLITE_BUSY for the process lifetime, which is the defect this change fixes.
func TestLazyDaemonWorkerBackend_DoesNotLatchFailure(t *testing.T) {
	t.Parallel()
	l := &lazyDaemonWorkerBackend{}
	var calls atomic.Int32
	l.build = func() (*daemonWorkerBackend, error) {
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
		t.Fatalf("build calls = %d, want 3 (the worker bridge must not latch a failure)", calls.Load())
	}
}

// TestLazyDaemonWorkerBackend_IncompatibleDBStaysFatalThroughHandler is the
// end-to-end shape the AC asks for: three dispatches through the handler path
// (l.dispatch, which every registered worker_* handler delegates to) each
// return a transport.ProtocolError with code STORAGE_INIT_FAILED whose message
// carries the incompatible-DB text. The build seam is exercised through that
// path, so this proves the error is never swallowed or turned into success.
func TestLazyDaemonWorkerBackend_IncompatibleDBStaysFatalThroughHandler(t *testing.T) {
	t.Parallel()
	backendErr := &sqlite.IncompatibleDatabaseError{Path: "weft.db", Detail: "missing from_status"}
	l := &lazyDaemonWorkerBackend{}
	l.build = func() (*daemonWorkerBackend, error) {
		return nil, backendErr
	}

	ctx := context.Background()
	pick := func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return b.handleRegister
	}
	for i := 0; i < 3; i++ {
		_, err := l.dispatch(ctx, json.RawMessage(`{}`), pick)
		if err == nil {
			t.Fatalf("worker dispatch %d returned no error; want STORAGE_INIT_FAILED", i+1)
		}
		var protoErr *transport.ProtocolError
		if !errors.As(err, &protoErr) {
			t.Fatalf("dispatch %d error is not *transport.ProtocolError: %v", i+1, err)
		}
		if protoErr.Code != "STORAGE_INIT_FAILED" {
			t.Fatalf("dispatch %d code = %q, want STORAGE_INIT_FAILED (%v)", i+1, protoErr.Code, err)
		}
		if !strings.Contains(protoErr.Message, "missing from_status") {
			t.Fatalf("dispatch %d message %q does not carry the incompatible-DB detail", i+1, protoErr.Message)
		}
	}
}
