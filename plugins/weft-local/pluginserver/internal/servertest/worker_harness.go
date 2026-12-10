package servertest

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

// WorkerID is the identity the harness's queue leaser claims under.
const WorkerID = "weft-local-worker"

// WorkerIdentity is the worker identity the harness registers with; its
// engines are the ones the harness's queue leaser serves.
func WorkerIdentity() coreworker.WorkerIdentity {
	return coreworker.WorkerIdentity{WorkerID: WorkerID, Engines: []string{"claude", "codex", "engine", "test"}, MaxParallel: 1, Version: "1.0"}
}

// WorkerHarness owns the long-lived store + a stdio session against a
// server that has the daemon worker_* handlers registered. Multiple sequential
// worker_* requests run against the same server lifecycle.
type WorkerHarness struct {
	StdioClient
	Root       string
	Store      *sqlite.SQLiteStore
	Leaser     *sqlite.SQLiteTaskLeaser
	TaskSvc    *service.TaskService
	Registry   *pluginserver.Registry
	Plugin     *weftlocal.Plugin
	BindingsMu sync.Mutex
	Bindings   map[string]coreproto.WorkerExecutionBinding
}

// NewWorkerHarness serves the daemon worker and lock handlers over stdio
// against a fresh SQLite store under t.TempDir.
func NewWorkerHarness(t *testing.T) *WorkerHarness {
	t.Helper()
	root := t.TempDir()
	dbPath := root + "/test.db"
	store, err := sqlite.New(dbPath, root, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root), weftlocal.WithRuntimeInputs(harnessRuntimeInputs(t)))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	components := pluginserver.RegisterPluginHandlers(registry, plugin)
	components = pluginserver.MergeComponents(components, pluginserver.RegisterDaemonWorkerHandlers(registry, plugin))
	lockComps, err := pluginserver.RegisterDaemonLockHandlers(registry, plugin)
	if err != nil {
		t.Fatalf("RegisterDaemonLockHandlers: %v", err)
	}
	components = pluginserver.MergeComponents(components, lockComps)
	server := pluginserver.NewServer("weft-local", "0.1.0", components, registry)

	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(context.Background(), pluginIn, pluginOut) }()

	hostWriter := transport.NewWriter(hostOut)
	hostReader := transport.NewReader(hostIn)

	if err := hostWriter.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		t.Fatalf("WriteFrame init: %v", err)
	}
	if _, err := hostReader.ReadFrame(); err != nil {
		t.Fatalf("ReadFrame init response: %v", err)
	}

	t.Cleanup(func() {
		_ = hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown})
		select {
		case <-errCh:
		case <-time.After(2 * time.Second):
		}
	})

	return &WorkerHarness{
		StdioClient: NewStdioClient(t, hostWriter, hostReader),
		Root:        root,
		Store:       store,
		Leaser:      sqlite.NewSQLiteTaskLeaser(store.DB(), WorkerID, WorkerIdentity().Engines),
		TaskSvc:     service.NewTaskService(service.DepsFromFullStore(store), service.WithCompletionDefinitions(service.NewWorkflowProcessDefinitionLookup(store, ""))),
		Registry:    registry,
		Plugin:      plugin,
	}
}

// harnessRuntimeInputs plays the composition root's runtimepath.Capture for
// the served plugin, from a HOME and runtime root this harness owns. It never
// reads the ambient environment, so worker registration's startup prune works
// under the test's temp directory and can never select the operator's ~/.weft.
func harnessRuntimeInputs(t *testing.T) runtimepath.Inputs {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir := runtimeenv.NewRuntimeRoot(t)
	tempDir := t.TempDir()
	return runtimepath.Inputs{
		RuntimeDir: runtimeDir,
		Home:       home,
		TempDir:    tempDir,
		Environment: []string{
			"HOME=" + home,
			runtimepath.Env + "=" + runtimeDir,
			"TMPDIR=" + tempDir,
		},
	}
}

// SeedTask creates a todo task (under a fresh project) and enqueues a hydrated
// task_spec for it.
func (h *WorkerHarness) SeedTask(taskSpec json.RawMessage, contract executor.TaskContract, engine string, wf *executor.WorkflowSpec) string {
	h.T.Helper()
	projSvc := service.NewProjectService(h.Store)
	proj, err := projSvc.Create(context.Background(), model.CreateProject{Name: "worker-e2e-project"})
	if err != nil {
		h.T.Fatalf("create project: %v", err)
	}
	task, err := h.TaskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: proj.ID,
		Title:     "worker e2e task",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		h.T.Fatalf("create task: %v", err)
	}
	rawPayload := MustEncodeQueuePayload(h.T, queuepayload.Spec{
		TaskSpec:       taskSpec,
		RequiredEngine: engine,
		Contract:       contract,
		Workflow:       wf,
	})
	if err := h.Leaser.Enqueue(context.Background(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     task.ID,
		RawPayload: rawPayload,
	}); err != nil {
		h.T.Fatalf("enqueue task: %v", err)
	}
	return task.ID
}

// MustResultBytes returns resp's result, failing t on a protocol error.
func MustResultBytes(t *testing.T, resp transport.Response) json.RawMessage {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result
}

// MustEncodeQueuePayload encodes spec as a queue row payload, failing t on error.
func MustEncodeQueuePayload(t testing.TB, spec queuepayload.Spec) json.RawMessage {
	t.Helper()
	raw, err := queuepayload.EncodeQueuePayload(spec)
	if err != nil {
		t.Fatalf("encode queue payload: %v", err)
	}
	return raw
}

// LeaseAndAckTask seeds a task, leases it and acknowledges the lease.
func (h *WorkerHarness) LeaseAndAckTask(t *testing.T) (string, coreproto.WorkerLeaseResult) {
	t.Helper()
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)

	leaseResp := h.Call("worker_lease", coreproto.WorkerLeaseParams{RunContractVersion: daemonproto.RunContractVersion})
	var lease coreproto.WorkerLeaseResult
	if err := json.Unmarshal(MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	MustResultBytes(t, h.Call("worker_ack", daemonproto.LeaseTokenParams{LeaseToken: lease.LeaseToken}))
	return taskID, lease
}

// LatestProgressNote reads the newest progress note recorded for taskID. Notes
// logged in the same timestamp tick are ordered by insertion (rowid), as the
// store's own progress listing orders them.
func (h *WorkerHarness) LatestProgressNote(t *testing.T, taskID string) string {
	t.Helper()
	var note string
	if err := h.Store.DB().QueryRow(
		`SELECT notes FROM task_progress WHERE task_id = ? ORDER BY logged_at DESC, rowid DESC LIMIT 1`,
		taskID,
	).Scan(&note); err != nil {
		t.Fatalf("read latest progress note: %v", err)
	}
	return note
}

// Call mirrors the upgraded host's explicit identity carriage after handout.
// Tests intentionally probing missing identity bypass this helper.
func (h *WorkerHarness) Call(method string, params any) transport.Response {
	if method == coreproto.MethodWorkerLease || method == daemonproto.MethodWorkerResolveRunBinding {
		host, err := procidentity.ProcessHostIdentity(h.T.Context())
		if err != nil {
			h.T.Fatalf("native process identity unavailable (machine/platform UUID, boot, process-view sources): %v", err)
		}
		switch p := params.(type) {
		case coreproto.WorkerLeaseParams:
			if p.ProcessDrainVersion == 0 {
				p.ProcessDrainVersion, p.ProcessHost = 1, host
			}
			params = p
		case daemonproto.WorkerResolveRunBindingParams:
			if p.ProcessDrainVersion == 0 {
				p.ProcessDrainVersion, p.ProcessHost = 1, host
			}
			params = p
		}
	}

	h.BindingsMu.Lock()
	defer h.BindingsMu.Unlock()
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			h.T.Fatal(err)
		}
		var object map[string]json.RawMessage
		if err = json.Unmarshal(raw, &object); err != nil {
			h.T.Fatal(err)
		}
		if object != nil && object["execution_id"] == nil && object["lease"] == nil {
			var token string
			_ = json.Unmarshal(object["lease_token"], &token)
			if token == "" && (method == daemonproto.MethodDaemonLock || method == daemonproto.MethodDaemonUnlock) {
				_ = json.Unmarshal(object["task_id"], &token)
			}
			if token == "" && method == "worker_gate_evaluation" {
				var record executor.GateEvaluationRecord
				_ = json.Unmarshal(object["record"], &record)
				token = record.TaskID
			}
			if binding, ok := h.Bindings[token]; ok {
				if object["lease_token"] != nil {
					object["lease_token"], err = json.Marshal(binding.Lease.Token)
					if err != nil {
						h.T.Fatal(err)
					}
				}
				object["execution_id"], err = json.Marshal(binding.ExecutionID)
				if err != nil {
					h.T.Fatal(err)
				}
				object["lease"], err = json.Marshal(binding.Lease)
				if err != nil {
					h.T.Fatal(err)
				}
				params = object
			}
		}
	}
	response := h.StdioClient.Call(method, params)
	if method == "worker_lease" && response.Error == nil {
		var lease coreproto.WorkerLeaseResult
		if err := json.Unmarshal(response.Result, &lease); err != nil {
			h.T.Fatal(err)
		}
		if h.Bindings == nil {
			h.Bindings = map[string]coreproto.WorkerExecutionBinding{}
		}
		h.Bindings[lease.LeaseToken] = coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
		h.Bindings[lease.TaskID] = h.Bindings[lease.LeaseToken]
	}
	return response
}
