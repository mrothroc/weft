package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type framedWorkerStore struct {
	store         *sqlite.SQLiteStore
	registry      *Registry
	register      transport.Request
	lease         transport.Request
	leasedTasks   []string
	editableTasks []string
	origin        public.ProcessHostIdentity
}

func newFramedWorkerStore(t *testing.T, n int) framedWorkerStore {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	opened, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	store := opened.(*sqlite.SQLiteStore)
	plugin, err := local.New("", local.WithStore(store), local.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	registry := NewRegistry()
	RegisterPluginHandlers(registry, plugin)
	if _, err := RegisterStorageHandlers(registry, plugin); err != nil {
		t.Fatal(err)
	}
	origin := public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	RegisterDaemonWorkerHandlers(registry, plugin, func(registration DaemonWorkerRegistration) {
		build := registration.backend.build
		registration.backend.build = func() (*daemonWorkerBackend, error) {
			backend, err := build()
			if err == nil {
				backend.captureProcessHost = func(ctx context.Context) (public.ProcessHostIdentity, error) { return origin, ctx.Err() }
			}
			return backend, err
		}
	})
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "concurrent worker"})
	if err != nil {
		t.Fatal(err)
	}
	leaser, err := plugin.DaemonCapabilities().NewTaskLeaser("fixture-worker", root, []string{"fixture-engine"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"prompt":"probe"}`), RequiredEngine: "fixture-engine"})
	if err != nil {
		t.Fatal(err)
	}
	f := framedWorkerStore{
		store: store, registry: registry, origin: origin,
		register: framedRequest("daemon", host.MethodWorkerRegister, "register", host.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "fixture-worker", Engines: []string{"fixture-engine"}, MaxParallel: 2, Labels: map[string]string{worker.ProjectRootLabel: root}}}),
		lease:    framedRequest("daemon", public.MethodWorkerLease, "lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: origin, RunContractVersion: host.RunContractVersion}),
	}
	for i := range n {
		task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: fmt.Sprintf("leased %d", i)})
		if err != nil {
			t.Fatal(err)
		}
		if err := leaser.Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RawPayload: payload}); err != nil {
			t.Fatal(err)
		}
		f.leasedTasks = append(f.leasedTasks, task.ID)
		task, err = store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: fmt.Sprintf("editable %d", i)})
		if err != nil {
			t.Fatal(err)
		}
		f.editableTasks = append(f.editableTasks, task.ID)
	}
	return f
}

func TestServerRegistrationAcknowledgmentPrecedesLease(t *testing.T) {
	f := newFramedWorkerStore(t, 1)
	session := startFramedTestSession(t, f.registry, nil)
	released, release := framedBarrier(t)
	entered := make(chan struct{})
	method := host.MethodWorkerRegister
	register := f.registry.handlers[key("daemon", method)]
	f.registry.Register("daemon", method, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		close(entered)
		select {
		case <-released:
			return register(ctx, raw)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	session.send(f.register)
	awaitFramedSignal(t, entered, "registration before publication")
	session.send(f.lease)
	release()
	if r := session.response(); r.RequestID != f.register.RequestID || r.Error != nil {
		t.Fatalf("register = %+v", r)
	}
	r := session.response()
	lease, err := public.DecodeWorkerLease(r.Result)
	if r.RequestID != f.lease.RequestID || r.Error != nil || err != nil || lease.TaskID != f.leasedTasks[0] {
		t.Fatalf("lease after registration = %+v, decode: %v", r, err)
	}
}

func seedFramedProcessRecords(t *testing.T, f framedWorkerStore, session *framedTestSession) map[string]public.WorkerProcessRecordParams {
	t.Helper()
	call := func(request transport.Request) transport.Response {
		t.Helper()
		session.send(request)
		response := session.response()
		if response.RequestID != request.RequestID || response.Error != nil {
			t.Fatalf("request %q failed: %+v", request.RequestID, response)
		}
		return response
	}
	call(f.register)
	finished := make(map[string]public.WorkerProcessRecordParams)
	for i := range f.leasedTasks {
		lease, err := public.DecodeWorkerLease(call(f.lease).Result)
		if err != nil || lease.ExecutionID == "" {
			t.Fatalf("invalid lease: %+v, %v", lease, err)
		}
		nonce := fmt.Sprintf("launch-%d", i)
		record := public.WorkerProcessRecordParams{
			Version: 1, Host: f.origin,
			Binding: executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Run: lease.Run},
			Record:  public.ProcessLaunchRecord{Nonce: nonce, Phase: "launch_pending"},
		}
		call(framedRequest("daemon", public.MethodWorkerProcessRecord, nonce+"-before", record))
		outages := uint64(0)
		record.Record = public.ProcessLaunchRecord{Nonce: nonce, Phase: "finished", Evidence: &execproc.ProcessEvidence{Nonce: nonce, NotStarted: true, DrainKnown: true}, Uncertainty: "none", OutageCount: &outages}
		finished[nonce] = record
	}

	return finished
}

func TestServerConcurrentProcessRecordsAndTaskUpdates(t *testing.T) {
	f := newFramedWorkerStore(t, 2)
	session := startFramedTestSession(t, f.registry, nil)
	finished := seedFramedProcessRecords(t, f, session)

	start, release := framedBarrier(t)
	entered := make(chan struct{}, 4)
	wrap := func(component, method string) {
		f.registry.mu.RLock()
		handler := f.registry.handlers[key(component, method)]
		f.registry.mu.RUnlock()
		f.registry.Register(component, method, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			entered <- struct{}{}
			select {
			case <-start:
				return handler(ctx, raw)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	}
	wrap("daemon", public.MethodWorkerProcessRecord)
	wrap("tasks", "update")
	previous, err := f.store.GetTask(t.Context(), f.editableTasks[0])
	if err != nil {
		t.Fatal(err)
	}
	db := f.store.DB()
	ctx, cancel := context.WithTimeout(t.Context(), framedTestLimit)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	before := db.Stats().WaitCount
	for id, record := range finished {
		session.send(framedRequest("daemon", public.MethodWorkerProcessRecord, id, record))
	}
	for i, id := range f.editableTasks {
		session.send(framedRequest("tasks", "update", fmt.Sprintf("update-%d", i), map[string]any{"task_id": id, "name": "updated", "status": "cancelled"}))
	}
	for range 4 {
		requireFramedEvent(t, entered, "concurrent mutation at dispatcher")
	}
	release()
	for db.Stats().WaitCount-before < 4 {
		if err := ctx.Err(); err != nil {
			t.Fatalf("waiting for the shared SQLite connection: %v", err)
		}
		runtime.Gosched()
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for range 4 {
		reply := session.response()
		if reply.Error != nil || seen[reply.RequestID] {
			t.Fatalf("failed or duplicate mutation: %+v", reply)
		}
		seen[reply.RequestID] = true
		if record, ok := finished[reply.RequestID]; ok {
			ack, err := public.DecodeWorkerProcessRecordResult(reply.Result)
			raw, marshalErr := json.Marshal(record)
			digest, digestErr := public.DispatchRequestDigest(raw)
			if err != nil || marshalErr != nil || digestErr != nil || ack.Nonce != record.Record.Nonce || ack.Phase != "finished" || ack.PayloadDigest != digest || ack.Replayed {
				t.Fatalf("invalid process receipt: %+v, %v %v %v", ack, err, marshalErr, digestErr)
			}
			var count int
			err = db.QueryRowContext(ctx, "SELECT count(*) FROM worker_process_launches WHERE queue_id = ? AND nonce = ? AND phase = 'finished' AND payload_digest = ?", record.Binding.Lease.Token, record.Record.Nonce, digest).Scan(&count)
			if err != nil || count != 1 {
				t.Fatalf("persisted receipt count = %d, %v", count, err)
			}
		}
	}
	for id := range finished {
		if !seen[id] {
			t.Fatalf("missing process response for %s", id)
		}
	}
	for i, id := range f.editableTasks {
		if !seen[fmt.Sprintf("update-%d", i)] {
			t.Fatalf("missing update response for %s", id)
		}
		task, err := f.store.GetTask(ctx, id)
		if err != nil || task.Title != "updated" || task.Status != model.TaskStatusCancelled {
			t.Fatalf("task after update = %+v, %v", task, err)
		}
		history, err := f.store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
		found := false
		for _, row := range history {
			found = found || row.ToStatus == "cancelled"
		}
		if err != nil || !found {
			t.Fatalf("missing committed status history: %+v, %v", history, err)
		}
	}
	request := framedRequest("storage", "update", "stale", map[string]any{
		"entity": "tasks", "id": previous.ID,
		"body": map[string]any{"title": "stale overwrite", "expected_updated_at": previous.UpdatedAt},
	})
	session.send(request)
	refused := session.response()
	if refused.RequestID != request.RequestID || refused.Error == nil || refused.Error.Code != transport.ProtocolCodeConflict {
		t.Fatalf("stale version = %+v", refused)
	}
}
