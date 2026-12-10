package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestBuildWorkerBackend_LocalDaemonWorkerUsesDaemonPluginWithoutCoreAuth(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)

	var seen pluginWorkerRequestLog
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.add(r.URL.Path)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Fatalf("plugin worker backend must not receive core Authorization header, got %q", got)
		}
		if !strings.HasPrefix(r.URL.Path, "/daemon/worker_") {
			t.Fatalf("unexpected plugin path %s", r.URL.Path)
		}

		switch r.URL.Path {
		case "/daemon/worker_register":
			writeJSONResponse(t, w, http.StatusOK, coreworker.RegisterResponse{
				WorkerID:          "plugin-worker-1",
				HeartbeatInterval: time.Second,
				Accepted:          true,
			})
		case "/daemon/worker_heartbeat":
			writeJSONResponse(t, w, http.StatusOK, coreworker.HeartbeatResponse{
				OK:         true,
				ServerTime: time.Now().UTC(),
			})
		case "/daemon/worker_lease":
			selection := fixtureWorkerLeaseSelection(t, r.Body)
			writeJSONResponse(t, w, http.StatusOK, map[string]any{
				"process_drain_version": selection.ProcessDrainVersion, "process_host": selection.ProcessHost,
				"run_contract_version": 1, "run_binding": wireRun("lease-1"), "lease_generation": "grant",
				"lease_token": "lease-1",
				"task_id":     "task-1",
				"task_spec":   json.RawMessage(`{"name":"plugin-owned lease"}`),
				"task_token":  "task-token-1",
				"contract": map[string]any{
					"execution_timeout": time.Minute,
					"gate_names":        []string{"verification"},
				},
			})
		case "/daemon/worker_ack":
			writeJSONResponse(t, w, http.StatusOK, map[string]bool{"ok": true})
		case "/daemon/worker_progress":
			writeJSONResponse(t, w, http.StatusOK, map[string]bool{"ok": true})
		case "/daemon/worker_output":
			writeJSONResponse(t, w, http.StatusOK, map[string]bool{"ok": true})
		case "/daemon/worker_complete":
			var body struct {
				Result struct{ Completion map[string]any }
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.Result.Completion["gate_evaluations"] != float64(0) || body.Result.Completion["revisions"] != float64(1) {
				t.Errorf("completion lost in plugin request: %v", body.Result.Completion)
			}
			writeJSONResponse(t, w, http.StatusOK, map[string]bool{"ok": true})
		default:
			t.Fatalf("unexpected plugin path %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	pm := plugin.NewPluginManager()
	if err := pm.Load([]plugin.DiscoveredPlugin{{
		Manifest: &plugin.Manifest{
			Name:      "remote-worker-plugin",
			Version:   "1.0.0",
			Transport: "http",
			Endpoint:  server.URL,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": &plugin.Component{Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery, Category: "execution", Trust: "local"}}},
			}),
		},
		Dir:    t.TempDir(),
		Source: plugin.SourceProject,
	}}); err != nil {
		t.Fatalf("Load plugin: %v", err)
	}
	if err := pm.Activate("remote-worker-plugin", []string{"daemon"}); err != nil {
		t.Fatalf("Activate plugin: %v", err)
	}

	identity := coreworker.WorkerIdentity{
		WorkerID:    "worker-local-1",
		Engines:     []string{"codex"},
		MaxParallel: 1,
		Version:     "1.0",
		Labels:      map[string]string{"project_root": t.TempDir()},
	}
	cfg := &daemon.Config{}
	cfg.Worker.PollInterval = time.Millisecond
	cfg.Worker.BackoffMax = time.Millisecond

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		cfg,
		canonicalTempDir(t),
		server.URL,
		false, // hasRemoteWorkerOperator: local daemon provider path
		identity,
		pm,
		capability.New(),
		workerCredentialSelection{},
		false,
	)
	if err != nil {
		t.Fatalf("buildWorkerBackend: %v", err)
	}
	if scopeID != "" {
		t.Fatalf("scopeID = %q, want empty because tenancy belongs to the plugin", scopeID)
	}

	reg, err := lifecycle.Register(context.Background(), identity)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reg.WorkerID != "plugin-worker-1" || !reg.Accepted {
		t.Fatalf("Register response = %+v, want accepted plugin-worker-1", reg)
	}
	lease, err := leaser.LeaseTask(context.Background())
	if err != nil {
		t.Fatalf("LeaseTask: %v", err)
	}
	if lease.TaskID != "task-1" || lease.LeaseToken != "lease-1" {
		t.Fatalf("lease = %+v, want task-1/lease-1", lease)
	}
	if lease.TaskToken != "task-token-1" {
		t.Fatalf("TaskToken = %q, want task-token-1", lease.TaskToken)
	}
	if err := reporter.AckTask(context.Background(), lease.LeaseToken); err != nil {
		t.Fatalf("AckTask: %v", err)
	}
	if err := reporter.Progress(context.Background(), lease.LeaseToken, 50, "working"); err != nil {
		t.Fatalf("Progress: %v", err)
	}
	outputReporter, ok := reporter.(executor.OutputReporter)
	if !ok {
		t.Fatal("plugin worker backend should support live output reporting")
	}
	if err := outputReporter.ReportOutput(context.Background(), lease.LeaseToken, "tail"); err != nil {
		t.Fatalf("ReportOutput: %v", err)
	}
	var completed executor.RunResult
	if err := json.Unmarshal([]byte(`{"success":true,"completion":{"gate_evaluations":0,"revisions":1,"scope":"current_run"}}`), &completed); err != nil {
		t.Fatal(err)
	}
	if err := reporter.Complete(context.Background(), lease.LeaseToken, completed); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	for _, path := range []string{
		"/daemon/worker_register",
		"/daemon/worker_lease",
		"/daemon/worker_ack",
		"/daemon/worker_progress",
		"/daemon/worker_output",
		"/daemon/worker_complete",
	} {
		if !seen.contains(path) {
			t.Fatalf("plugin path %s was not called; saw %v", path, seen.snapshot())
		}
	}
}

type pluginWorkerRequestLog struct {
	mu    sync.Mutex
	paths []string
}

func (l *pluginWorkerRequestLog) add(path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paths = append(l.paths, path)
}

func (l *pluginWorkerRequestLog) contains(path string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.paths {
		if p == path {
			return true
		}
	}
	return false
}

func (l *pluginWorkerRequestLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.paths))
	copy(out, l.paths)
	return out
}

func TestWorkerBackendReceivesConfiguredIdentity(t *testing.T) {
	capacityLookup(t, "codex")
	setup, err := prepareWorkerExecution(context.Background(), capacityConfig(3, capacityExecutor("codex", "codex", 2)), t.TempDir(), "payload-worker", executor.VerbosityDefault)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	backend := &pluginWorkerBackend{routeFn: func(_ context.Context, method string, in, out any) error {
		called = true
		if method != daemonproto.MethodWorkerRegister {
			t.Fatalf("method = %s", method)
		}
		got := in.(daemonproto.WorkerRegisterParams).Identity
		if got.MaxParallel != 2 {
			t.Fatalf("local registered max_parallel = %d, want 2", got.MaxParallel)
		}
		if got.WorkerID != setup.identity.WorkerID || len(got.Engines) != 1 || got.Engines[0] != "codex" {
			t.Fatalf("registration identity = %+v", got)
		}
		return nil
	}}
	if _, err := backend.Register(context.Background(), setup.identity); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("registration was not transmitted")
	}
}

func TestRepeatedWorkerErrorMappingStillVerifiesIdentity(t *testing.T) {
	binding := executor.LeaseBinding{TaskID: "task", ExecutionID: "run", Lease: executor.LeaseRef{Token: "token"}}
	wire := public.LeaseLossError(executor.LeaseLoss{TaskID: "task", ExecutionID: "other-run", Lease: binding.Lease, Reason: executor.LeaseLossOwnerMismatch})
	initiallyMapped := mapPluginWorkerError(wire)
	err := MapPluginWorkerError(executor.WithLeaseBinding(context.Background(), binding), initiallyMapped)
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.ExecutionID != binding.ExecutionID || lost.Loss.Reason != executor.LeaseLossRenewalUnavailable {
		t.Fatalf("repeated mapping bypassed execution verification: %v", err)
	}
}

func TestDirectWorkerRouteMapsLeaseLossExactlyOnce(t *testing.T) {
	binding := executor.LeaseBinding{TaskID: "task", ExecutionID: "run", Lease: executor.LeaseRef{Token: "token"}}
	ctx := executor.WithLeaseBinding(context.Background(), binding)
	for _, envelope := range []bool{false, true} {
		for _, executionID := range []string{"run", "foreign"} {
			wire := public.LeaseLossError(executor.LeaseLoss{TaskID: "task", ExecutionID: executionID, Lease: binding.Lease, Reason: executor.LeaseLossOwnerMismatch})
			backend := &pluginWorkerBackend{router: progressTestRouter(t, envelope, wire)}
			err := backend.AckTask(ctx, binding.Lease.Token)
			var lost *executor.LeaseLostError
			if !errors.As(err, &lost) {
				t.Fatal(err)
			}
			var nested *executor.LeaseLostError
			if errors.As(errors.Unwrap(lost), &nested) {
				t.Fatal("route nested LeaseLostError")
			}
			want := executor.LeaseLossOwnerMismatch
			if executionID != binding.ExecutionID {
				want = executor.LeaseLossRenewalUnavailable
			}
			if lost.Loss.ExecutionID != binding.ExecutionID || lost.Loss.Reason != want {
				t.Fatalf("route bypassed bound identity: %+v", lost.Loss)
			}
		}
	}
}
