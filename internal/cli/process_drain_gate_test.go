package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	coreworker "wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	workercred "wefthq.dev/weft/internal/worker"
)

func TestProcessDrainSelectedGateBothConstructors(t *testing.T) {
	for _, declared := range []bool{false, true} {
		for _, credential := range []bool{false, true} {
			pm := plugin.NewPluginManager()
			transport := &notRegisteredMockTransport{}
			caps := []plugin.CapabilityDecl{}
			if declared {
				caps = append(caps, plugin.CapabilityDecl{Name: public.CapabilityProcessDrainHold})
			}
			manifest := &plugin.Manifest{Name: "selected-provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: caps}})}
			pm.InsertTestPlugin("selected-provider", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, Transport: transport, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
			t.Cleanup(func() { _ = pm.Close() })
			router := plugin.NewComponentRouter(pm)
			_, source, _ := newPluginWorkerBackend(router)
			if credential {
				_, source, _ = newPluginWorkerCredentialBackend(router, nil, workercred.Credential{})
			}
			p := source.(executor.ProcessDrainPolicyProvider).ProcessDrainPolicy()
			if p.HoldsUnknown != declared || p.Provider != "selected-provider" {
				t.Fatalf("wrong selected declaration: %+v", p)
			}
			var backend *pluginWorkerBackend
			switch b := source.(type) {
			case *pluginWorkerBackend:
				backend = b
			case *pluginWorkerCredentialBackend:
				backend = b.pluginWorkerBackend
			}
			manifest.Components.Get("daemon").Capabilities = nil
			if backend.ProcessDrainPolicy() != p {
				t.Fatal("policy was not captured")
			}
			var frames []map[string]json.RawMessage
			backend.routeFn = func(_ context.Context, _ string, v any, _ any) error {
				raw, _ := json.Marshal(v)
				var f map[string]json.RawMessage
				_ = json.Unmarshal(raw, &f)
				var old struct {
					LeaseToken string                   `json:"lease_token"`
					Reason     string                   `json:"reason"`
					Event      executor.EscalationEvent `json:"event"`
					Loss       executor.LeaseLoss       `json:"loss"`
				}
				decodeErr := jsonstrict.Decode(raw, &old)
				if declared && decodeErr == nil || !declared && decodeErr != nil {
					t.Fatalf("wrong old strict compatibility: declared=%v err=%v", declared, decodeErr)
				}
				frames = append(frames, f)
				return nil
			}
			drain := executor.DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}}
			port := source.(executor.ProcessDrainReporter)
			if err := port.FailWithDrain(t.Context(), "secret-lease-token", "EXECUTION_TIMEOUT", drain); err != nil {
				t.Fatal(err)
			}
			if err := port.EscalateWithDrain(t.Context(), "secret-lease-token", executor.EscalationEvent{}, drain); err != nil {
				t.Fatal(err)
			}
			if err := backend.ReportLeaseLoss(executor.WithProcessDrainEvidence(t.Context(), drain), executor.LeaseLoss{}); err != nil {
				t.Fatal(err)
			}
			for _, frame := range frames {
				_, sent := frame["process_drain"]
				if sent != declared {
					t.Fatalf("gate=%v sent=%v", declared, sent)
				}
			}
		}
	}
}
func TestLegacyProcessDrainWarnUsesOnlyFingerprint(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	b := &pluginWorkerBackend{drainPolicy: executor.ProcessDrainPolicy{Provider: "provider"}}
	ref := executor.LeaseRef{Token: "secret-full-lease-token", Generation: "generation"}
	binding := executor.LeaseBinding{ExecutionID: "execution", TaskID: "task", Lease: ref}
	// An arbitrary observation cause, engine output and credentials never enter
	// the settlement observer's closed arguments/log allowlist.
	b.ObserveProcessSettlement(t.Context(), binding, executor.DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "secret-arbitrary-cause"})
	line := logs.String()
	if !strings.Contains(line, "WARN") || !strings.Contains(line, coreworker.LeaseID(ref)) {
		t.Fatalf("missing WARN/fingerprint: %s", line)
	}
	for _, secret := range []string{ref.Token, "secret-arbitrary-cause", "access_token", "refresh_token", "task_spec", "workspace_path", "credential"} {
		if strings.Contains(line, secret) {
			t.Fatalf("secret-bearing WARN: %s", line)
		}
	}
	var object map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &object); err != nil {
		t.Fatal(err)
	}
	for key := range object {
		switch key {
		case "time", "level", "msg", "provider", "run_id", "execution_id", "task_id", "lease_id":
		default:
			t.Fatalf("unexpected log field %s", key)
		}
	}
	_ = public.MethodWorkerFail
}

func TestProcessDrainIgnoresUnselectedDeclaration(t *testing.T) {
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	for _, item := range []struct {
		name, source string
		declared     bool
	}{{"chosen", plugin.SourceProject, false}, {"other", plugin.SourceBundled, true}} {
		caps := []plugin.CapabilityDecl{}
		if item.declared {
			caps = append(caps, plugin.CapabilityDecl{Name: public.CapabilityProcessDrainHold})
		}
		pm.InsertTestPlugin(item.name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: item.name, Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: caps}})}, Source: item.source}, Transport: &notRegisteredMockTransport{}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	}
	_, source, _ := newPluginWorkerBackend(plugin.NewComponentRouter(pm))
	if p := source.(executor.ProcessDrainPolicyProvider).ProcessDrainPolicy(); p.Provider != "chosen" || p.HoldsUnknown {
		t.Fatalf("unselected declaration affected policy: %+v", p)
	}
}

func TestLegacyProcessDrainSettlementPublishesRuntimeMarker(t *testing.T) {
	runtimeRoot := t.TempDir()
	if err := os.Chmod(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtimeRoot)
	reg, err := runtimeregistry.NewWithInputs(runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	process, err := procidentity.Probe(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	id := "process-drain-worker"
	root := t.TempDir()
	if err := reg.Write(runtimeregistry.Entry{WorkerID: id, PID: os.Getpid(), StartedAt: process.StartedAt, Exe: process.Exe, Cwd: root, ProjectRoot: root, Mode: runtimeregistry.ModeForeground}); err != nil {
		t.Fatal(err)
	}
	b := &pluginWorkerBackend{drainPolicy: executor.ProcessDrainPolicy{Provider: "provider"}}
	closeObserver := installWorkerProcessDrainObserver(b, id, root, runtimepath.Capture())
	binding := executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: executor.LeaseRef{Token: "private-lease-canary", Generation: "generation"}}
	executor.ObserveProcessSettlement(executor.CaptureProcessDrainContext(t.Context(), b), binding)
	closeObserver()
	entry, err := reg.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	if entry.LastProcessDrain == nil || entry.LastProcessDrain.LeaseID != coreworker.LeaseID(binding.Lease) {
		t.Fatal("legacy settle marker was not published")
	}
	raw, _ := json.Marshal(entry)
	if strings.Contains(string(raw), binding.Lease.Token) {
		t.Fatal("runtime marker contains bearer token")
	}
}

type drainRefreshTransport struct {
	credential workercred.Credential
	frames     []json.RawMessage
}

func (m *drainRefreshTransport) Send(_ context.Context, request *plugin.Request) (*plugin.Response, error) {
	response := &plugin.Response{Type: plugin.TypeResponse, RequestID: request.RequestID, Result: json.RawMessage(`null`)}
	if request.Method == host.MethodWorkerRefresh {
		raw, err := json.Marshal(host.WorkerRefreshResult{Credential: m.credential})
		response.Result = raw
		return response, err
	}
	m.frames = append(m.frames, append(json.RawMessage(nil), request.Params...))
	if len(m.frames) == 1 {
		response.Error = &plugin.ProtocolError{Code: host.CodeUnauthorized, Message: "expired"}
	}
	return response, nil
}
func (*drainRefreshTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (*drainRefreshTransport) Close() error { return nil }
func TestProcessDrainCredentialRefreshRetriesIdenticalEvidence(t *testing.T) {
	credential := workercred.Credential{WorkerID: "worker", AccessToken: "access-canary", RefreshToken: "refresh-canary", AccessTokenExpiry: time.Now().Add(time.Hour), Attributes: map[string]string{"tenant_id": "tenant"}}
	transport := &drainRefreshTransport{credential: credential}
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	manifest := &plugin.Manifest{Name: "provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainHold}}}})}
	pm.InsertTestPlugin("provider", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, Transport: transport, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	sourceStore := &memoryWorkerCredentialSource{credential: credential}
	_, source, _ := newPluginWorkerCredentialBackend(plugin.NewComponentRouter(pm), sourceStore, credential)
	if err := source.(executor.ProcessDrainReporter).FailWithDrain(t.Context(), "lease-token", "EXECUTION_TIMEOUT", executor.DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}}); err != nil {
		t.Fatal(err)
	}
	if len(transport.frames) != 2 || !bytes.Equal(transport.frames[0], transport.frames[1]) || !bytes.Contains(transport.frames[0], []byte(`"process_drain"`)) {
		t.Fatal("refresh stripped or changed frozen evidence")
	}
}

// This uses discovery, the captured binding, the embedded binary, guarded
// dispatch and both strict codecs; no manually injected grant-policy bit.
func TestBundledProcessDrainGateEndToEnd(t *testing.T) {
	for _, terminal := range []string{"fail", "escalate", "loss", "proven-timeout", "census-stall"} {
		t.Run(terminal, func(t *testing.T) { testBundledProcessDrainSettlement(t, terminal) })
	}
}

func testBundledProcessDrainSettlement(t *testing.T, terminal string) {
	t.Helper()
	_, root := setupOneShotDaemonProject(t)
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(processfixture.SingleStageProcessYAML), 0600); err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	router, cleanup, err := newOneShotDaemonRouterImpl(root, "bundled process drain", host.MethodWorkerList)
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	if err != nil {
		t.Fatal(err)
	}
	_, source, _ := newPluginWorkerBackend(router)
	backend := source.(*pluginWorkerBackend)
	if p := backend.ProcessDrainPolicy(); p.Provider != "weft-local" || !p.HoldsUnknown {
		t.Fatalf("bundled provider contract is undeclared: %+v", p)
	}
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		response, err := router.RouteDaemon(ctx, &plugin.Request{Type: plugin.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: "bundled-drain-" + method})
		if err != nil {
			return nil, err
		}
		return host.DecodeDaemonResponse(method, response)
	}
	seedDispatchProviderProject(t, router.RouteStorage, "drain")
	queue := &fifoQueue{invoke: invoke}
	queue.client = mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"test-engine"} })
	if err := queue.client.ValidateRunContract(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "sdlc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := timefmt.Format(time.Now())
	if _, err := db.Exec("UPDATE projects SET id='drain-project', created_at=?, updated_at=? WHERE name='drain'", now, now); err != nil {
		t.Fatal(err)
	}
	const taskID = "bundled-drain-task"
	if _, err := db.Exec("INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES(?,'drain-project','drain contract',?,?)", taskID, now, now); err != nil {
		t.Fatal(err)
	}
	reg := iexecutor.NewExecutorRegistry()
	reg.RegisterAdapter("noop", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return iexecutor.NewMockExecutor(), nil })
	if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "test-engine", Adapter: "noop"}}); err != nil {
		t.Fatal(err)
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
		ProjectRoot: root, LocalEnqueuer: mcp.NewLocalEnqueuer(reg, queue),
		DispatchDeps: &mcp.DispatchDeps{Hydrator: dispatchTestHydrator{}}, ProcessResolver: resolver,
	})
	if err := runTasksDispatch(t.Context(), io.Discard, tool, mcp.DispatchParams{TaskID: taskID, Executor: "test-engine", Force: true}); err != nil {
		t.Fatal(err)
	}
	nativeProcessRecoveryFixtureHost(t)
	identity := coreworker.WorkerIdentity{WorkerID: "bundled-drain-worker", Engines: []string{"test-engine"}, MaxParallel: 1, Version: "1.0", Labels: map[string]string{coreworker.ProjectRootLabel: root, public.ProcessDrainWorkspaceLabel: public.ProcessDrainWorkspaceLeaseIsolated}}
	if registered, err := backend.Register(t.Context(), identity); err != nil || !registered.Accepted {
		t.Fatalf("register: %+v %v", registered, err)
	}
	lease, err := backend.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}})
	if err := backend.AckTask(ctx, lease.LeaseToken); err != nil {
		t.Fatal(err)
	}

	drain := executor.DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "census unavailable"}
	var releaseCensus func()
	switch terminal {
	case "census-stall":
		drain, releaseCensus = censusStallDrain(t)
		err = backend.FailWithDrain(ctx, lease.LeaseToken, "PROCESS_DRAIN_UNCONFIRMED", drain)
	case "proven-timeout":
		drain = executor.DrainEvidence{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "unstarted-fixture", NotStarted: true, DrainKnown: true}}}
		err = backend.FailWithDrain(ctx, lease.LeaseToken, "EXECUTION_TIMEOUT", drain)
	case "fail":
		err = backend.FailWithDrain(ctx, lease.LeaseToken, "EXECUTION_TIMEOUT", drain)
	case "escalate":
		err = backend.EscalateWithDrain(ctx, lease.LeaseToken, executor.EscalationEvent{TaskID: taskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "review retained attempt"}, drain)
	case "loss":
		err = backend.ReportLeaseLoss(executor.WithProcessDrainEvidence(ctx, drain), executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: taskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()})
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, err := invoke(t.Context(), host.MethodWorkerList, json.RawMessage(`{"include_process_drains":true}`))
	if err != nil {
		t.Fatal(err)
	}
	listed, err := host.DecodeWorkerListResult(raw, true)
	if err != nil {
		t.Fatal(err)
	}
	var holds []public.WorkerProcessDrainStatus
	for _, worker := range listed.Workers {
		holds = append(holds, worker.ProcessDrains...)
	}
	if terminal == "proven-timeout" {
		if len(holds) != 0 {
			t.Fatalf("proven timeout retained capacity: %+v", holds)
		}
	} else {
		if len(holds) != 1 || holds[0].HoldID == "" || holds[0].HoldRevision == 0 || holds[0].Drain == nil || holds[0].Drain.State != "unknown" || holds[0].ExecutionID != lease.ExecutionID || holds[0].HeldAt == nil {
			t.Fatalf("unknown timeout did not preserve a visible hold: %+v", holds)
		}
	}
	if strings.Contains(string(raw), lease.LeaseToken) {
		t.Fatal("listing leaked lease bearer token")
	}
	if terminal == "census-stall" {
		withProcessDrainCLI(t, router)
		registry, err := runtimeregistry.NewWithInputs(runtimepath.Capture())
		if err != nil {
			t.Fatal(err)
		}
		entries, err := registry.List()
		if err != nil || len(entries) != 0 {
			t.Fatalf("census-stall fixture needs an empty local roster: entries=%+v err=%v", entries, err)
		}
		assertListed := func() public.WorkerProcessDrainStatus {
			t.Helper()
			out, diagnostic, err := executeProcessDrainList(t, true)
			if err != nil || diagnostic != "" {
				t.Fatalf("census-stall JSON listing failed: %v %s", err, diagnostic)
			}
			var result host.WorkerListResult
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err)
			}
			var found []public.WorkerProcessDrainStatus
			for _, worker := range result.Workers {
				if worker.WorkerID == identity.WorkerID {
					if worker.ProcessDrainMode != "hold_v1" {
						t.Fatalf("census-stall hold mode lost: %+v", worker)
					}
					found = append(found, worker.ProcessDrains...)
				}
			}
			if len(found) != 1 {
				t.Fatalf("census-stall hold missing from registered worker-list handler: %s", out)
			}
			hold := found[0]
			if hold.State != "held_unknown" || hold.Provider != "weft-local" || hold.HoldID != holds[0].HoldID || hold.HoldRevision != holds[0].HoldRevision || hold.TaskID != taskID || hold.ExecutionID != lease.ExecutionID || hold.RunID != lease.Run.RunID || hold.LeaseID != coreworker.LeaseID(executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}) || hold.ExecutionCorrelation != "available" || hold.HeldAt == nil || hold.ObservedAt.IsZero() || result.ObservedAt == nil || result.ObservedAt.Before(*hold.HeldAt) || hold.Drain == nil || hold.Drain.State != "unknown" || !reflect.DeepEqual(hold.Drain.Evidence, drain.Evidence) {
				t.Fatalf("census-stall listing lost acquisition/evidence/age: %+v", hold)
			}
			text, diagnostic, err := executeProcessDrainList(t, false)
			if err != nil || diagnostic != "" {
				t.Fatalf("census-stall text listing failed: %v %s", err, diagnostic)
			}
			for _, part := range []string{identity.WorkerID, "state=held_unknown", "hold_id=" + hold.HoldID, "hold_revision=" + strconv.FormatUint(hold.HoldRevision, 10), "age=", taskID, lease.ExecutionID, "initial_sample_error", `"drain_known":false`} {
				if !strings.Contains(text, part) {
					t.Fatalf("census-stall text listing lost %q: %s", part, text)
				}
			}
			if strings.Contains(text, "age=unavailable") || strings.Contains(text+out, lease.LeaseToken) {
				t.Fatal("census-stall listing lost age or exposed lease bearer")
			}
			return hold
		}
		before := assertListed()
		releaseCensus() // Probe return only; witness A orders the late core write.
		after := assertListed()
		if before.HoldID != after.HoldID || before.HoldRevision != after.HoldRevision || !reflect.DeepEqual(before.Drain, after.Drain) {
			t.Fatalf("late probe changed the persisted hold: before=%+v after=%+v", before, after)
		}
	}
	// Allocation captured the declaration from the provider, not worker labels.
	var required bool
	if err := db.QueryRow("SELECT process_drain_hold_required FROM task_queue WHERE task_id=?", taskID).Scan(&required); err != nil || !required {
		t.Fatalf("allocation lost declared hold policy: required=%v err=%v", required, err)
	}

	// Put real runnable work behind the settled grant: an empty queue would not
	// prove that the registered parallel limit accounts for the held capacity.
	const nextID = "bundled-drain-successor"
	if _, err := db.Exec("INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES(?,'drain-project','next attempt',?,?)", nextID, now, now); err != nil {
		t.Fatal(err)
	}
	if err := runTasksDispatch(t.Context(), io.Discard, tool, mcp.DispatchParams{TaskID: nextID, Executor: "test-engine", Force: true}); err != nil {
		t.Fatal(err)
	}
	next, err := backend.LeaseTask(t.Context())
	if terminal == "proven-timeout" {
		if err != nil || next == nil || next.TaskID != nextID {
			t.Fatalf("proven drain did not retire capacity: lease=%+v err=%v", next, err)
		}
	} else if !errors.Is(err, executor.ErrNoTasks) {
		t.Fatalf("held slot admitted successor: lease=%+v err=%v", next, err)
	}
}

// No embedding: optional native diagnostic/sampler methods must not bypass Census.
type heldSlotCensusProbe struct {
	native   procidentity.ExecutionProbe
	calls    atomic.Int32
	entered  chan context.Context
	release  chan struct{}
	returned chan struct{}
}

func (p *heldSlotCensusProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return p.native.Capture(ctx, pid)
}

func (p *heldSlotCensusProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	if p.calls.Add(1) == 1 {
		p.entered <- ctx
		defer close(p.returned) // Does not synchronize boundedCensus's later exit mark.
		<-p.release             // Deliberately ignore cancellation to model a stalled syscall.
	}
	return p.native.Census(ctx)
}

func censusStallDrain(t *testing.T) (executor.DrainEvidence, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ctx = executor.WithAttemptDrain(ctx)
	collector := executor.AttemptDrainFromContext(ctx)
	p := &heldSlotCensusProbe{entered: make(chan context.Context, 1), release: make(chan struct{}), returned: make(chan struct{})}
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessEvidenceCollector(ctx, collector), p)
	r, w, err := os.Pipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish; exit 0")
	cmd.Stdin = r
	execproc.ConfigureCommand(cmd)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(p.release) }) }
	joined := false
	startedOK := false
	t.Cleanup(func() {
		release()
		_ = w.Close()
		_ = r.Close()
		cancel()
		if startedOK && !joined {
			_ = execproc.WaitObserved(ctx, cmd)
		}
		if startedOK {
			<-p.returned // Probe cleanup only, including a failed listing assertion.
		}
	})
	started := make(chan error, 1)
	go func() { started <- execproc.StartObserved(ctx, cmd) }()
	select {
	case initial := <-p.entered:
		select {
		case <-initial.Done():
			if !errors.Is(initial.Err(), context.DeadlineExceeded) {
				t.Fatal("initial census did not expire", initial.Err())
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	case err := <-started:
		t.Fatalf("launch did not enter census barrier: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
		startedOK = true
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_ = w.Close()
	err = execproc.WaitObserved(ctx, cmd)
	joined = true
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) || observation.Reason != "PROCESS_DRAIN_UNCONFIRMED" {
		t.Fatalf("census-stall fixture did not produce unconfirmed drain: %v", err)
	}
	drain := collector.Snapshot()
	if drain.State != "unknown" || len(drain.Evidence) != 1 || !drain.Evidence[0].Joined || drain.Evidence[0].DrainKnown || drain.Evidence[0].InitialSample == nil || !strings.Contains(drain.Evidence[0].Reason, "initial_sample_error=1") {
		t.Fatalf("collector lost real census-stall evidence: %+v", drain)
	}
	return drain, func() {
		release()
		select {
		case <-p.returned:
		case <-ctx.Done():
			t.Fatal("late census probe did not return", ctx.Err())
		}
	}
}
