package app

import (
	"context"
	"encoding/json"
	"errors"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreexecutor "wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func bindingFixture(t *testing.T, root string, remote bool) (*plugin.PluginManager, *plugin.ComponentRouter, *characterizationAppTransport) {
	t.Helper()
	pm := plugin.NewPluginManager()
	tr := &characterizationAppTransport{tag: "owner-a"}
	characterizationInsertAppPlugin(pm, tr.tag, plugin.SourceBundled, tr, "daemon")
	t.Cleanup(func() { _ = pm.Close() })
	router := plugin.NewComponentRouter(pm)
	setCharacterizationDaemonFleet(pm, tr.tag, remote)
	mp, _ := pm.GetPlugin(tr.tag)
	mp.Discovered.Dir = filepath.Join(root, "installed", tr.tag)
	return pm, router, tr
}
func resolveBindingFixture(t *testing.T, root string, router *plugin.ComponentRouter) DaemonBindings {
	t.Helper()
	b, err := ResolveDaemonBindings(root, executor.NewExecutorRegistry(), mcp.DispatchDeps{}, nil, nil, router, nil, nil, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closer, ok := b.Deps.EventSubscriber.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
		if closer, ok := b.Deps.EscalationProvider.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	})
	return b
}

type bindingMethodRefusal struct {
	plugin.Transport
	method string
	calls  int
}

func (p *bindingMethodRefusal) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	if req.Method == p.method {
		p.calls++
		return &plugin.Response{Error: &plugin.ProtocolError{Code: "method_not_found", Message: "method absent: " + req.Method}}, nil
	}
	return p.Transport.Send(ctx, req)
}

type bindingEscalationProbe struct {
	escalation.EscalationProvider
	reads *int
}

func (p *bindingEscalationProbe) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
	(*p.reads)++
	return p.EscalationProvider.ListPendingEscalations(ctx)
}
func (p *bindingEscalationProbe) ResolveEscalation(ctx context.Context, id, answer, by string) (*escalation.Escalation, error) {
	(*p.reads)++
	return p.EscalationProvider.ResolveEscalation(ctx, id, answer, by)
}
func (p *bindingEscalationProbe) CountPendingEscalations(ctx context.Context) (int, error) {
	(*p.reads)++
	return p.EscalationProvider.(escalation.PendingCountProvider).CountPendingEscalations(ctx)
}
func (p *bindingEscalationProbe) Close() error {
	return p.EscalationProvider.(interface{ Close() error }).Close()
}

func TestResolveDaemonBindingsDecisionMatrix(t *testing.T) {
	t.Run("Local ownership, credentials present", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		id := characterizationSeedEscalation(t, root, "local-with-credentials")
		_, router, _ := bindingFixture(t, root, false)
		for _, token := range []string{"present-fake", ""} {
			t.Setenv("WEFT_API_KEY", token)
			t.Setenv("WEFT_API_URL", "https://credentials.invalid")
			b := resolveBindingFixture(t, root, router)
			if b.Deps.EscalationProvider == nil {
				t.Fatal("selected local owner did not attach escalation access with credentials")
			}
			rows, err := b.Deps.EscalationProvider.ListPendingEscalations(context.Background())
			if err != nil || len(rows) != 1 || rows[0].ID != id {
				t.Fatalf("local owner rows=%+v err=%v", rows, err)
			}
			absent := t.TempDir()
			lazy := resolveBindingFixture(t, absent, router)
			if _, err := lazy.Deps.EscalationProvider.ListPendingEscalations(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(absent, ".weft", "daemon.db")); !os.IsNotExist(err) {
				t.Fatalf("created absent database: %v", err)
			}
		}
	})
	t.Run("Cloud lifecycle without fleet", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		pm, router, tr := bindingFixture(t, root, false)
		mp, _ := pm.GetPlugin(tr.tag)
		mp.Discovered.Manifest.Components.Get("daemon").Capabilities = []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "cloud"}}
		b := resolveBindingFixture(t, root, router)
		if b.Deps.Enqueuer == nil || b.Deps.LocalEnqueuer != nil || b.Deps.QueueAdmin != nil || b.Mode.RemoteFleet {
			t.Fatal("cloud lifecycle enqueue placement inferred from fleet absence")
		}
		if err := b.Deps.Enqueuer.SubmitTask(context.Background(), appAdmissionRequest()); err != nil {
			t.Fatal(err)
		}
		if tr.count("enqueue") != 1 {
			t.Fatal("remote lifecycle enqueue did not reach owner")
		}
	})
	t.Run("Cloud ownership, no usable credentials", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		characterizationSeedEscalation(t, root, "forbidden-local-row")
		_, router, _ := bindingFixture(t, root, true)
		opens, reads := 0, 0
		original := daemonEscalationProvider
		daemonEscalationProvider = func(path string) escalation.EscalationProvider {
			opens++
			return &bindingEscalationProbe{EscalationProvider: original(path), reads: &reads}
		}
		t.Cleanup(func() { daemonEscalationProvider = original })
		for _, token := range []string{"", "unusable-token", "present-fake"} {
			t.Setenv("WEFT_API_KEY", token)
			b := resolveBindingFixture(t, root, router)
			_, err := b.Deps.EscalationProvider.ListPendingEscalations(context.Background())
			if !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) {
				t.Fatalf("list refusal=%v", err)
			}
			_, err = b.Deps.EscalationProvider.ResolveEscalation(context.Background(), "forbidden-local-row", "yes", "operator")
			if !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) {
				t.Fatalf("resolve refusal=%v", err)
			}
			_, err = b.Deps.EscalationProvider.(escalation.PendingCountProvider).CountPendingEscalations(context.Background())
			if !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) {
				t.Fatalf("count refusal=%v", err)
			}
		}
		if opens != 0 || reads != 0 {
			t.Fatalf("remote owner touched local store: opens=%d reads=%d", opens, reads)
		}
		// A remote inventory error cannot be masked by available configured rows.
		writeDaemonYAML(t, root, "executors:\n  - name: engine\n    adapter: test\n")
		failurePM, failureRouter, failureTransport := bindingFixture(t, root, true)
		mp, _ := failurePM.GetPlugin(failureTransport.tag)
		mp.Transport = &bindingMethodRefusal{Transport: failureTransport, method: "workers"}
		b := resolveBindingFixture(t, root, failureRouter)
		if _, err := b.Deps.WorkerLister.ListWorkers(context.Background()); err == nil {
			t.Fatal("local rows hid remote refusal")
		}
	})
	for _, remote := range []bool{false, true} {
		name := "Mixed owners: remote storage/local daemon"
		if remote {
			name = "Mixed owners: local storage/remote daemon"
		}
		t.Run(name, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			writeDaemonYAML(t, root, "executors:\n  - name: engine\n    adapter: test\n")
			pm, router, tr := bindingFixture(t, root, remote)
			storage := &characterizationAppTransport{tag: "storage-owner"}
			characterizationInsertAppPlugin(pm, storage.tag, plugin.SourceUser, storage, "storage")
			store, _ := pm.GetPlugin(storage.tag)
			trust := "cloud"
			if remote {
				trust = "local"
			}
			store.Discovered.Manifest.Components.Get("storage").Capabilities = []plugin.CapabilityDecl{{Name: "storage:" + trust, Trust: trust}}
			resource := &characterizationAppTransport{tag: "resource-owner"}
			characterizationInsertAppPlugin(pm, resource.tag, plugin.SourceUser, resource, "workspace", "resources")
			b := resolveBindingFixture(t, root, router)
			if b.Mode.Owner != tr.tag || b.Mode.RemoteFleet != remote {
				t.Fatalf("mode=%+v", b.Mode)
			}
			gates, hasGateReader := b.Deps.MetricsQuerier.(mcp.GateEvalLister)
			fields := []bool{b.Deps.StatusQuerier != nil, b.Deps.ModelValidator != nil, b.Deps.MetricsQuerier != nil, hasGateReader, b.Deps.PatchDownloader != nil, b.Deps.QueueAdmin != nil, b.Deps.EventSubscriber != nil, b.Deps.Enqueuer != nil}
			for i, present := range fields {
				if present != remote {
					t.Fatalf("surface %d present=%t remote=%t", i, present, remote)
				}
			}
			enqueuer := b.Deps.LocalEnqueuer
			if remote {
				enqueuer = b.Deps.Enqueuer
			}
			if err := enqueuer.SubmitTask(context.Background(), appAdmissionRequest()); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Deps.CostsQuerier.GetCostsSummary(context.Background(), "", "", time.Time{}); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Deps.ConsumerLiveness.LastConsumerPulse(context.Background(), root); err != nil {
				t.Fatal(err)
			}
			if tr.count("enqueue") != 1 || len(storage.calls) != 0 {
				t.Fatalf("wrong route daemon=%v storage=%v", tr.calls, storage.calls)
			}
			rows, err := b.Deps.WorkerLister.(mcp.RowLister).ListRows(context.Background())
			if err != nil || len(rows) == 0 || rows[0].Executor == nil {
				t.Fatalf("lost local inventory %+v %v", rows, err)
			}
			// Independent resource owners remain pinned independently of daemon/storage.
			if b.Deps.WorkspaceUploader == nil || b.Router.Binding("resources").Owner != resource.tag || b.Router.Binding("workspace").Owner != resource.tag {
				t.Fatal("mixed resource binding missing")
			}
			if uploaded, err := b.Deps.WorkspaceUploader.Upload(context.Background(), "probe", root); err != nil || uploaded.ArtifactURI != resource.tag {
				t.Fatalf("workspace owner=%+v %v", uploaded, err)
			}
			if b.Deps.DispatchDeps.KnowledgeSearch == nil {
				t.Fatal("resource search missing")
			}
			if _, err := b.Deps.DispatchDeps.KnowledgeSearch(context.Background(), "probe", "subject", 1); err != nil {
				t.Fatal(err)
			}
			resource.mu.Lock()
			resourceCalls := append([]string(nil), resource.calls...)
			resource.mu.Unlock()
			if len(resourceCalls) != 2 || resourceCalls[0] != "workspace/upload" || resourceCalls[1] != "resources/query" {
				t.Fatalf("resource owners=%v", resourceCalls)
			}
			if remote {
				b.Deps.EventSubscriber.Subscribe("probe")
				select {
				case <-b.Deps.EventSubscriber.Events():
				case <-time.After(2 * time.Second):
					t.Fatal("event owner did not deliver")
				}
				_, err = b.Deps.StatusQuerier.GetTaskStatus(context.Background(), "probe")
				if err != nil {
					t.Fatal(err)
				}
				_, err = b.Deps.ModelValidator.ListAvailableModels(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				_, err = b.Deps.MetricsQuerier.GetOmegaMetrics(context.Background(), time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				_, err = gates.ListGateEvaluations(context.Background(), "probe")
				if err != nil {
					t.Fatal(err)
				}
				_, err = b.Deps.PatchDownloader.Download(context.Background(), "probe")
				if err != nil {
					t.Fatal(err)
				}
				_, err = b.Deps.QueueAdmin.ListQueuedTasks(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, method := range []string{"status", "models", "metrics", "gate_evaluations", "patch_download", "queue"} {
					if tr.count(method) != 1 {
						t.Fatalf("%s wrong owner", method)
					}
				}
			}
		})
	}
	t.Run("Task-watch mixed owners", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		for _, remote := range []bool{false, true} {
			_, router, _ := bindingFixture(t, root, remote)
			pinned, err := ResolveDaemonRouting(router)
			if err != nil {
				t.Fatal(err)
			}
			mode, err := ResolveDaemonOwner(pinned, root)
			if err != nil || mode.RemoteFleet != remote {
				t.Fatalf("watch mode %+v %v", mode, err)
			}
		}
	})
	t.Run("Untrusted operator declaration", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		for _, tc := range []struct {
			name, trust, source, dir, transport string
			want                                bool
		}{
			{"local trust", "local", plugin.SourceUser, "outside", "stdio", false},
			{"unknown trust", "unknown", plugin.SourceUser, "outside", "stdio", false},
			{"project source", "cloud", plugin.SourceProject, "outside", "stdio", false},
			{"project path", "cloud", plugin.SourceUser, filepath.Join(root, ".weft", "plugins", "spoof"), "stdio", false},
			{"http", "cloud", plugin.SourceUser, "outside", "http", false},
			{"trusted control", "cloud", plugin.SourceUser, "outside", "stdio", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pm, router, tr := bindingFixture(t, root, false)
				mp, _ := pm.GetPlugin(tr.tag)
				mp.Discovered.Source = tc.source
				mp.Discovered.Dir = tc.dir
				mp.Discovered.Manifest.Transport = tc.transport
				mp.Discovered.Manifest.Components.Get("daemon").Capabilities = append(mp.Discovered.Manifest.Components.Get("daemon").Capabilities, plugin.CapabilityDecl{Name: "daemon:worker-operator", Trust: tc.trust})
				mode, err := ResolveDaemonOwner(router, root)
				if err != nil || mode.TrustedRemoteOperator != tc.want {
					t.Fatalf("mode=%+v err=%v want=%t", mode, err, tc.want)
				}
			})
		}
	})
	t.Run("Absent methods", func(t *testing.T) {
		t.Run("liveness refuses redispatch before writes", testBindingRedispatchMissingLiveness)
		root := characterizationAppIsolation(t)
		for _, method := range []string{"workers", "queue", "status", "event_poll", "worker_liveness", daemon.MethodTaskGet, "workflow_start_state"} {
			t.Run(method, func(t *testing.T) {
				pm, router, tr := bindingFixture(t, root, true)
				mp, _ := pm.GetPlugin(tr.tag)
				missing := &bindingMethodRefusal{Transport: tr, method: method}
				mp.Transport = missing
				b := resolveBindingFixture(t, root, router)
				invoke := newDaemonInvoke(b.Router)
				_, err := invoke(context.Background(), method, json.RawMessage(`{}`))
				var protocol *plugin.ProtocolError
				if !errors.As(err, &protocol) || protocol.Code != "method_not_found" || missing.calls != 1 {
					t.Fatalf("refusal=%v calls=%d", err, missing.calls)
				}
				if tr.count("enqueue") != 0 || tr.count("work_session_begin") != 0 || tr.count(daemon.MethodTaskReopenForRedispatch) != 0 {
					t.Fatal("missing method performed writes")
				}
			})
		}
	})
	t.Run("Selected unavailable owner", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		pm, router, lower := bindingFixture(t, root, false)
		failed := &characterizationAppTransport{tag: "preferred-failed"}
		characterizationInsertAppPlugin(pm, failed.tag, plugin.SourceProject, failed, "daemon")
		mp, _ := pm.GetPlugin(failed.tag)
		mp.State = plugin.StateFailed
		if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
			t.Fatal(err)
		}
		_, err := ResolveDaemonBindings(root, executor.NewExecutorRegistry(), mcp.DispatchDeps{}, nil, nil, router, nil, nil, runtimepath.Capture())
		if err == nil || !strings.Contains(err.Error(), failed.tag) {
			t.Fatalf("failed preferred=%v", err)
		}
		if len(lower.calls) != 0 {
			t.Fatalf("fallback invoked: %v", lower.calls)
		}
	})
	t.Run("Absent daemon owner", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		b := resolveBindingFixture(t, root, nil)
		if b.Deps.EscalationProvider != nil || b.Deps.StatusQuerier != nil || b.Deps.QueueAdmin != nil {
			t.Fatal("absence invented provider")
		}
		if _, err := b.Deps.WorkerLister.ListWorkers(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Override-field structural/behavioural AC", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		_, router, _ := bindingFixture(t, root, false)
		b := resolveBindingFixture(t, root, router)
		if b.Deps.QueueAdmin != nil {
			t.Fatal("local lister became queue admin")
		}
	})
	t.Run("Auth AC", func(t *testing.T) {
		root := characterizationAppIsolation(t)
		for _, key := range []string{"WEFT_API_URL", "WEFT_WORKER_API_URL", "WEB_APP_URL", "WEFT_AUTH_TOKEN_PATH"} {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(root, ".weft", "plugins", "auth-fixture")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := plugin.Manifest{Name: "auth-fixture", Version: "1.0.0", Transport: "http", Endpoint: "https://auth.invalid", Components: plugin.NewComponentMap(map[string]*plugin.Component{"auth": {Enabled: true, Config: map[string]any{"api_url": "https://auth.invalid/api"}}})}
		raw, err := yaml.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, ".weft", "config.json")
		if err := os.WriteFile(path, []byte(`{"plugins_disabled":["auth-fixture"]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if got := authconfig.Load(root); got.APIURL != "" {
			t.Fatalf("disabled defaults=%+v", got)
		}
		if names := authconfig.DisabledAuthURLProviders(root); len(names) != 1 || names[0] != "auth-fixture" {
			t.Fatalf("diagnostic names=%v", names)
		}
		if err := os.WriteFile(path, []byte(`{"plugins_disabled":[]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if got := authconfig.Load(root); got.APIURL != "https://auth.invalid/api" {
			t.Fatalf("enabled defaults=%+v", got)
		}
	})
	// Positive and negative latch rows deliberately remain adjacent.
	for _, kind := range []string{"escalation owner", "worker-inventory owner", "no-op reconcile", "unrelated refresh"} {
		name := "Refresh AC: " + kind
		if kind == "no-op reconcile" || kind == "unrelated refresh" {
			name = "Refresh negative latch: " + kind
		}
		t.Run(name, func(t *testing.T) { testDaemonBindingRefresh(t, kind) })
	}
}

// This adapter supplies a real neutral workflow context so redispatch reaches
// its liveness permission check, instead of refusing at an earlier lookup.
type bindingRedispatchTransport struct {
	plugin.Transport
	owner string
}

func (p *bindingRedispatchTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	var result any
	switch req.Method {
	case daemon.MethodTaskGet:
		result = map[string]any{"found": true, "task": map[string]any{"id": "probe", "status": p.owner, "title": "probe"}}
	case daemon.MethodTaskProjectProcessName:
		result = map[string]any{"process_name": "simple-pipeline"}
	case "workflow_start_state":
		result = map[string]any{"start_state": "pending", "source": "fixture", "process_name": "simple-pipeline"}
	default:
		return p.Transport.Send(ctx, req)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Result: raw}, nil
}
func testBindingRedispatchMissingLiveness(t *testing.T) {
	root := characterizationAppIsolation(t)
	characterizationSeedEscalation(t, root, "probe")
	pm, router, tr := bindingFixture(t, root, false)
	missing := &bindingMethodRefusal{Transport: tr, method: "worker_liveness"}
	mp, _ := pm.GetPlugin(tr.tag)
	mp.Transport = &bindingRedispatchTransport{Transport: missing, owner: tr.tag}
	b, err := ResolveDaemonBindings(root, executor.NewExecutorRegistry(), mcp.DispatchDeps{}, nil, nil, router, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}), nil, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closer, ok := b.Deps.EscalationProvider.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	})
	tool := mcp.NewDaemonToolWithDeps(executor.NewExecutorRegistry(), b.Deps)
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": "redispatch", "task_id": "probe", "model": "fixture-model"}
	result, err := tool.Handle(context.Background(), req)
	if err != nil || result == nil || !result.IsError {
		t.Fatalf("missing liveness result=%+v %v", result, err)
	}
	if missing.calls != 1 {
		t.Fatalf("redispatch did not reach liveness refusal: calls=%d result=%+v", missing.calls, result)
	}
	if tr.count("work_session_begin") != 0 || tr.count(daemon.MethodTaskReopenForRedispatch) != 0 || tr.count("enqueue") != 0 {
		t.Fatalf("permission refusal performed writes: %v", tr.calls)
	}
}

type localInboxTransport struct {
	plugin.Transport
	requests []public.LocalPendingEscalationsParams
}

func (p *localInboxTransport) Send(ctx context.Context, request *plugin.Request) (*plugin.Response, error) {
	if request.Method != public.MethodLocalPendingEscalations {
		return p.Transport.Send(ctx, request)
	}
	params, err := public.DecodeLocalPendingEscalationsParams(request.Params)
	if err != nil {
		return nil, err
	}
	p.requests = append(p.requests, params)
	return &plugin.Response{Result: json.RawMessage(`[{"id":"decision","task_id":"task","question":"Proceed?","metadata":{"workflow_state":"review","origin_stage":"implement"}}]`)}, nil
}

func TestPinnedLocalInboxRecoveryLookup(t *testing.T) {
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	base := &characterizationAppTransport{tag: "weft-local"}
	characterizationInsertAppPlugin(pm, base.tag, plugin.SourceBundled, base, "daemon")
	managed, _ := pm.GetPlugin(base.tag)
	inbox := &localInboxTransport{Transport: base}
	managed.Transport = inbox
	bindings := resolveBindingFixture(t, t.TempDir(), plugin.NewComponentRouter(pm))
	reader := bindings.Deps.PendingEscalationReader()
	for _, read := range []func(context.Context) (escalation.PendingReport, error){reader.ReadLegacy, reader.Read} {
		result, err := read(t.Context())
		if err != nil || result.Count != 1 || result.Escalations[0].ID != "decision" {
			t.Fatalf("inbox report=%+v, err=%v", result, err)
		}
	}
	local, ok := bindings.Deps.EscalationProvider.(*guardedEscalations)
	if !ok {
		t.Fatalf("local inbox uses %T", bindings.Deps.EscalationProvider)
	}
	rows, err := local.PendingLocalEscalations(t.Context(), "task")
	if err != nil || len(rows) != 1 || rows[0].Metadata["workflow_state"] != "review" ||
		rows[0].Metadata["origin_stage"] != "implement" {
		t.Fatalf("task lookup=%+v, err=%v", rows, err)
	}
	if len(inbox.requests) != 3 || inbox.requests[0].TaskID != "" || inbox.requests[1].TaskID != "" || inbox.requests[2].TaskID != "task" {
		t.Fatalf("unexpected provider lookups=%+v", inbox.requests)
	}
}

func TestAdhocClaimReportingFollowsDaemonCapability(t *testing.T) {
	for _, tc := range []struct {
		name            string
		remote, reports bool
	}{{"local", false, true}, {"hosted", true, true}, {"older", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			pm, router, tr := bindingFixture(t, root, tc.remote)
			if tc.reports {
				owner, _ := pm.GetPlugin(tr.tag)
				daemon := owner.Discovered.Manifest.Components.Get("daemon")
				daemon.Capabilities = append(daemon.Capabilities, plugin.CapabilityDecl{Name: public.CapabilityAdhocClaim, Trust: daemon.Capabilities[0].Trust})
			}
			b := resolveBindingFixture(t, root, router)
			if b.Deps.Adhoc.ClaimReporting != tc.reports {
				t.Fatalf("claim reporting=%t, want %t", b.Deps.Adhoc.ClaimReporting, tc.reports)
			}
		})
	}
}

func TestAdhocGateAuditFollowsDaemonCapability(t *testing.T) {
	for _, declared := range []bool{false, true} {
		root := characterizationAppIsolation(t)
		pm, router, tr := bindingFixture(t, root, true)
		if declared {
			owner, _ := pm.GetPlugin(tr.tag)
			component := owner.Discovered.Manifest.Components.Get("daemon")
			component.Capabilities = append(component.Capabilities, plugin.CapabilityDecl{Name: public.CapabilityGateEvaluationV2, Trust: component.Capabilities[0].Trust})
		}
		b := resolveBindingFixture(t, root, router)
		audit, err := b.Deps.Adhoc.GateAudit.Project(coreexecutor.GateEvaluationRecord{SchemaVersion: 2, Effort: "high"})
		if (err == nil) != declared || declared && audit.Effort != "high" {
			t.Fatalf("declared=%v audit=%+v err=%v", declared, audit, err)
		}
	}
}
