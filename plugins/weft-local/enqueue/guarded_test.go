package enqueue_test

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestGuardedLocalQueueAdapterUsesReceiptPath(t *testing.T) {
	store := newTestDB(t)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	params, _ := guardedProviderFixture(t, plugin, store)
	backend, err := plugin.DaemonCapabilities().NewDispatchLifecycleBackend()
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enqueue.NewGuardedSQLiteEnqueuer(store, backend)
	if err != nil {
		t.Fatal(err)
	}
	guarded, ok := queue.(*enqueue.GuardedSQLiteEnqueuer)
	if !ok {
		t.Fatal("factory returned a primitive queue")
	}
	if err = guarded.ValidateLifecycleContract(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		raw, e := json.Marshal(params)
		if e != nil {
			t.Fatal(e)
		}
		result, e := guarded.SubmitDispatch(t.Context(), raw)
		if e != nil {
			t.Fatal(e)
		}
		encoded, e := json.Marshal(result)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = hostproto.DecodeGuardedEnqueueResult(encoded, params); e != nil {
			t.Fatal(e)
		}
		params.AvailableExecutors = []string{}
	}
	var count int
	if err = store.DB().QueryRow(`SELECT count(*) FROM task_queue`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("guarded local replay rows=%d err=%v", count, err)
	}
}

type missingAdmissionStore struct{ storage.Store }

func TestGuardedLocalQueueFactoryRequiresAdmissionPort(t *testing.T) {
	store := newTestDB(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	backend, err := p.DaemonCapabilities().NewDispatchLifecycleBackend()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		store   storage.Store
		backend daemonproto.DispatchLifecycleBackend
	}{
		{"missing_admission", missingAdmissionStore{}, backend},
		{"missing_lifecycle", store, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queue, err := enqueue.NewGuardedSQLiteEnqueuer(tc.store, tc.backend)
			var pe *transport.ProtocolError
			if queue != nil || !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleRequired {
				t.Fatalf("factory negotiated a partial queue: %v", err)
			}
		})
	}
}

func TestGuardedLocalQueueForwardsLifecycleAndAcceptance(t *testing.T) {
	store := newTestDB(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	params, _ := guardedProviderFixture(t, p, store)
	provider, err := p.DaemonCapabilities().NewDispatchLifecycleBackend()
	if err != nil {
		t.Fatal(err)
	}
	queue, err := enqueue.NewGuardedSQLiteEnqueuer(store, provider)
	if err != nil {
		t.Fatal(err)
	}
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(executor.ExecutorConfig) (executor.Executor, error) { return nil, nil })
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "engine", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	local := dispatch.NewLocalEnqueuer(registry, queue)
	port, ok := any(local).(dispatch.GuardedProvider)
	if !ok {
		t.Fatal("local wrapper hides guarded provider")
	}
	backend, err := port.LifecycleBackend(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	read := daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: *params.LifecycleBinding, Handle: *params.LifecycleHandle, ExpectedProviderNamespace: params.ExpectedDedupNamespaceID}
	initial, err := backend.Read(t.Context(), read)
	if err != nil || initial.Phase != "open" || len(initial.Receipts) != 0 {
		t.Fatalf("real lifecycle read: %v", err)
	}
	first, err := port.SubmitGuarded(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	registry = executor.NewExecutorRegistry()
	local = dispatch.NewLocalEnqueuer(registry, queue)
	port = local
	params.AvailableExecutors = []string{}
	second, err := port.SubmitGuarded(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	if first.LifecycleReceipt == nil || second.LifecycleReceipt == nil || first.LifecycleReceipt.EffectID != second.LifecycleReceipt.EffectID || !first.LifecycleReceipt.AcknowledgedAt.Equal(second.LifecycleReceipt.AcknowledgedAt) {
		t.Fatal("historical acceptance changed")
	}
	snapshot, err := backend.Read(t.Context(), read)
	if err != nil || snapshot.Phase != "accepted" || len(snapshot.Receipts) != 1 {
		t.Fatalf("retained acceptance unavailable: %v", err)
	}
	var rows int
	if err = store.DB().QueryRow(`SELECT count(*) FROM task_queue`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("queue cardinality %d: %v", rows, err)
	}
}

func TestGuardedLocalQueueRefusesPrimitiveBackend(t *testing.T) {
	store := newTestDB(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	params, _ := guardedProviderFixture(t, p, store)
	local := dispatch.NewLocalEnqueuer(nil, enqueue.NewSQLiteEnqueuer(store.DB()))
	for _, call := range []func() error{func() error { _, err := local.LifecycleBackend(t.Context()); return err }, func() error { _, err := local.SubmitGuarded(t.Context(), params); return err }} {
		var refusal *dispatch.ProviderLifecycleUnavailableError
		if err := call(); !errors.As(err, &refusal) {
			t.Fatalf("primitive backend was not a typed refusal: %v", err)
		}
	}
	var rows int
	if err = store.DB().QueryRow(`SELECT count(*) FROM task_queue`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("primitive fallback inserted rows=%d: %v", rows, err)
	}
}
