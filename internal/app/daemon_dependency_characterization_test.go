package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/auth"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func characterizationAppIsolation(t *testing.T) string {
	t.Helper()
	var tempDir string
	for _, key := range []string{"HOME", "WEFT_HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "TMPDIR"} {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, dir)
		if key == "TMPDIR" {
			tempDir = dir
		}
	}
	// NewSocketSubscriber would bind a loopback listener. Keep these tests
	// network-free by making its private discovery path unavailable; remote
	// event wiring must still attach through the existing protocol-only arm.
	if err := os.WriteFile(filepath.Join(tempDir, "weft-task-events"), []byte("no sockets in characterization"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"WEFT_DB", "WEFT_API_URL", "WEFT_API_KEY", "WEFT_API_TOKEN", "WEFT_WORKER_API_URL", "WEB_APP_URL", "WEFT_AUTH_TOKEN_PATH", "WEFT_PLUGIN_CONFIG"} {
		t.Setenv(key, "")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	original := http.DefaultTransport
	http.DefaultTransport = characterizationNoNetwork{t: t}
	t.Cleanup(func() { http.DefaultTransport = original })
	return root
}

type characterizationNoNetwork struct{ t *testing.T }

func (n characterizationNoNetwork) RoundTrip(req *http.Request) (*http.Response, error) {
	n.t.Errorf("unexpected HTTP request: %s %s", req.Method, req.URL)
	return nil, fmt.Errorf("characterization forbids HTTP")
}

type characterizationAppTransport struct {
	mu     sync.Mutex
	tag    string
	source string
	calls  []string
}

func (p *characterizationAppTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	p.mu.Lock()
	p.calls = append(p.calls, req.Component+"/"+req.Method)
	p.mu.Unlock()
	var result any = map[string]any{"owner": p.tag}
	source := p.source
	if source == "" {
		source = mcp.SourceCloud
	}
	switch req.Method {
	case daemonproto.MethodLocalPendingEscalations:
		return &plugin.Response{
			Type:      plugin.TypeResponse,
			RequestID: req.RequestID,
			Error:     daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "inbox recovery method is unavailable", daemonproto.ErrorKindMethodNotFound),
		}, nil
	case hostproto.MethodRunContract:
		result = hostproto.RunContractResult{Version: hostproto.RunContractVersion, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: hostproto.PoolAdmissionDedupContract, DedupNamespaceID: p.tag}
	case daemonproto.MethodDispatchLifecycleContract:
		result = appLifecycleContract(p.tag)
	case hostproto.MethodEnqueue:
		ack, err := appAdmissionAcknowledgment(req.Params)
		if err != nil {
			return nil, err
		}
		result = ack
	case "workers":
		result = map[string]any{"workers": []mcp.WorkerInfo{{WorkerID: "configured:engine", Source: mcp.SourceCloud, Status: "online"}, {WorkerID: p.tag, Source: source, Status: "online"}}}
	case "queue":
		result = map[string]any{"tasks": []mcp.QueuedTaskInfo{{TaskID: p.tag}}}
	case "models":
		result = map[string]any{"available": true, "models": []string{p.tag}}
	case "status":
		result = map[string]any{"task_id": p.tag, "status": "queued"}
	case "gate_evaluations":
		result = map[string]any{"gate_evaluations": []any{}}
	case "patch_download":
		result = map[string]any{"available": true, "patch_content": []byte(p.tag)}
	case "event_poll":
		result = map[string]any{"events": []any{map[string]any{"task_id": "probe", "type": "task.completed"}}, "cursor": "fixture"}
	case daemon.MethodTaskProjectProcessName:
		result = map[string]any{"process_name": p.tag}
	case daemon.MethodTaskGet:
		result = map[string]any{"found": true, "task": map[string]any{"id": p.tag, "title": p.tag, "status": "queued"}}
	case daemon.MethodTaskDispatchConfig:
		result = map[string]any{"escalated_state": p.tag}
	case daemon.MethodHydrateTask:
		result = map[string]any{"quest": map[string]any{"name": p.tag}}
	case daemonproto.MethodPoolAdmissionCheck:
		params, err := daemonproto.DecodePoolAdmissionCheckParams(req.Params)
		if err != nil {
			return nil, err
		}
		result = daemonproto.PoolAdmissionCheckResult{
			PoolAdmissionCheckParams: params, Reason: daemonproto.AdmissionReasonTaskHoldConflict,
		}
	case daemon.MethodPrerequisiteCheck:
		result = map[string]any{"may_begin": true, "reason": p.tag}
	case "work_session_begin":
		result = map[string]any{"session_id": p.tag}
	case daemon.MethodTaskCreate:
		result = map[string]any{"task_id": p.tag}
	case "workflow_start_state":
		result = map[string]any{"start_state": p.tag, "source": "fixture", "process_name": p.tag}
	case "upload":
		result = map[string]any{"object_path": p.tag, "sha256": "fixture"}
	case "query":
		result = map[string]any{"results": []any{}}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, nil
}
func (p *characterizationAppTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (p *characterizationAppTransport) Close() error { return nil }
func (p *characterizationAppTransport) count(method string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, call := range p.calls {
		if call == "daemon/"+method {
			count++
		}
	}
	return count
}
func characterizationInsertAppPlugin(pm *plugin.PluginManager, name string, source string, transport *characterizationAppTransport, components ...string) {
	decls := map[string]*plugin.Component{}
	active := map[string]bool{}
	for _, component := range components {
		decls[component] = &plugin.Component{Enabled: true}
		if component == "daemon" {
			decls[component].Capabilities = []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}
		}
		active[component] = true
	}
	pm.InsertTestPlugin(name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: name, Transport: "stdio", Components: plugin.NewComponentMap(decls)}, Source: source}, Transport: transport, State: plugin.StateActive, ActiveComps: active})
}
func characterizationAppManager(t *testing.T, components ...string) (*plugin.PluginManager, *plugin.ComponentRouter, *characterizationAppTransport) {
	t.Helper()
	pm := plugin.NewPluginManager()
	transport := &characterizationAppTransport{tag: "owner-A"}
	characterizationInsertAppPlugin(pm, "owner-A", plugin.SourceBundled, transport, components...)
	t.Cleanup(func() {
		if err := pm.Close(); err != nil {
			t.Error(err)
		}
	})
	return pm, plugin.NewComponentRouter(pm), transport
}
func characterizationBuildAppDeps(t *testing.T, root string, router *plugin.ComponentRouter, services serviceBundle) (mcp.DaemonToolDeps, *mcp.LocalWorkerLister) {
	t.Helper()
	deps, local, _ := buildDaemonToolDeps(root, "", executor.NewExecutorRegistry(), services.dispatchDeps, services.sessionBeginner, services.prereqPolicy, router, nil, nil, runtimepath.Capture())
	if closer, ok := deps.EventSubscriber.(interface{ Close() error }); ok {
		t.Cleanup(func() {
			if err := closer.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if closer, ok := deps.EscalationProvider.(interface{ Close() error }); ok {
		t.Cleanup(func() {
			if err := closer.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	return deps, local
}
func characterizationSeedEscalation(t *testing.T, root, tag string) string {
	t.Helper()
	store, err := daemonesc.NewStore(filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.CreateEscalation(context.Background(), &daemonesc.Escalation{TaskID: tag, Question: tag, ExecutorName: "fixture"})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return created.ID
}

func TestDaemonDependencyResolutionCharacterization_EscalationCredentialMatrix(t *testing.T) {
	root := characterizationAppIsolation(t)
	id := characterizationSeedEscalation(t, root, "unique-local-escalation")
	_, router, _ := characterizationAppManager(t, "daemon")
	for _, canCloud := range []bool{false, true} {
		for _, isCloud := range []bool{false, true} {
			t.Run(fmt.Sprintf("canCloud=%t/isCloudMode=%t", canCloud, isCloud), func(t *testing.T) {
				pm, ownerRouter, transport := characterizationAppManager(t, "daemon")
				setCharacterizationDaemonFleet(pm, transport.tag, isCloud)
				deps, _ := characterizationBuildAppDeps(t, root, ownerRouter, serviceBundle{})
				if deps.EscalationProvider == nil {
					t.Fatal("selected owner must supply local access or a named refusal regardless of credentials")
				}
				if isCloud {
					rows, err := deps.EscalationProvider.ListPendingEscalations(context.Background())
					if !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) || len(rows) != 0 {
						t.Fatalf("remote owner returned local access: %+v %v", rows, err)
					}
					return
				}
				rows, err := deps.EscalationProvider.ListPendingEscalations(context.Background())
				if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].TaskID != "unique-local-escalation" {
					t.Fatalf("local rows=%+v err=%v", rows, err)
				}
			})
		}
	}
	t.Run("empty-root", func(t *testing.T) {
		for _, token := range []string{"", "present-fake"} {
			t.Setenv("WEFT_API_KEY", token)
			deps, _ := characterizationBuildAppDeps(t, "", nil, serviceBundle{})
			if deps.EscalationProvider != nil {
				t.Fatal("empty root must omit provider")
			}
		}
	})
	t.Run("missing-file-remains-lazy", func(t *testing.T) {
		absent := t.TempDir()
		if err := os.MkdirAll(filepath.Join(absent, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		deps, _ := characterizationBuildAppDeps(t, absent, router, serviceBundle{})
		rows, err := deps.EscalationProvider.ListPendingEscalations(context.Background())
		if err != nil || len(rows) != 0 {
			t.Fatalf("absent rows=%v err=%v", rows, err)
		}
		if _, err := os.Stat(filepath.Join(absent, ".weft", "daemon.db")); !os.IsNotExist(err) {
			t.Fatalf("reader created absent store: %v", err)
		}
	})
	// Full construction pins the actual NewWithContext credential computation,
	// including a plugin auth client that has never been authenticated. HTTP is
	// blocked by the isolation helper; all bundled runtime plugins are disabled.
	for _, tc := range []struct {
		name, url, key                              string
		authComponent, suppliedClient, wantProvider bool
		coreRead                                    bool
	}{
		{name: "no-url", authComponent: true, wantProvider: true},
		{name: "daemon-only-core-read", coreRead: true, wantProvider: true},
		{name: "url-no-key-no-client", url: "https://fixture.invalid", wantProvider: true},
		{name: "url-and-key", url: "https://fixture.invalid", key: "fake-key", wantProvider: true},
		{name: "key-without-url", key: "fake-key", wantProvider: true},
		{name: "supplied-client-without-url", suppliedClient: true, wantProvider: true},
		{name: "url-and-supplied-client", url: "https://fixture.invalid", suppliedClient: true, wantProvider: true},
		{name: "url-and-unauthenticated-plugin-client", url: "https://fixture.invalid", authComponent: true, wantProvider: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bootRoot := t.TempDir()
			dir := filepath.Join(bootRoot, ".weft", "plugins", "boot-fixture")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			components := map[string]*plugin.Component{"storage": {Enabled: true}, "daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}}}
			if tc.coreRead {
				delete(components, "storage")
			}
			if tc.authComponent {
				components["auth"] = &plugin.Component{Enabled: true}
			}
			manifest := plugin.Manifest{Name: "boot-fixture", Version: "1.0.0", Transport: "http", Endpoint: "https://fixture.invalid", Components: plugin.NewComponentMap(components)}
			raw, err := yaml.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			discovered, err := plugin.DiscoverAllIncludingDisabled(bootRoot)
			if err != nil {
				t.Fatal(err)
			}
			var disabled []string
			for _, dp := range discovered {
				if dp.Manifest.Name != "boot-fixture" {
					disabled = append(disabled, dp.Manifest.Name)
				}
			}
			cfg := &config.Config{PluginsDisabled: disabled, Process: "characterization-missing"}
			original := appDiscoverProcessProvider
			appDiscoverProcessProvider = func(string, map[string]struct{}) (process.ProcessProvider, error) {
				return process.NewProcessProviderFromMap(nil), nil
			}
			t.Cleanup(func() { appDiscoverProcessProvider = original })
			var supplied auth.Client
			if tc.suppliedClient {
				_, authRouter, _ := characterizationAppManager(t, "auth")
				supplied = plugin.NewPluginAuthClient(authRouter, tc.url)
			}
			ctx := context.Background()
			if tc.coreRead {
				ctx = WithCoreReadBoot(ctx)
			}
			host, err := NewWithContext(ctx, filepath.Join(bootRoot, ".weft", "sdlc.db"), bootRoot, &config.ResolvedConfig{Config: cfg, ProjectRoot: bootRoot}, supplied, tc.url, tc.key, capability.New(), false, false, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := host.Close(); err != nil {
					t.Error(err)
				}
			})
			counter := host.DaemonTool().EscalationHintCounter()
			if (counter != nil) != tc.wantProvider {
				t.Fatalf("actual boot local provider=%t want=%t", counter != nil, tc.wantProvider)
			}
			if counter != nil {
				count, err := counter.CountPendingEscalations(context.Background())
				if err != nil || count != 0 {
					t.Fatalf("empty boot store count=%d err=%v", count, err)
				}
			}
			if tc.coreRead {
				reader := host.PendingEscalationReader()
				cold, err := reader.Read(t.Context())
				if err != nil || cold.Count != 0 || cold.Escalations == nil {
					t.Fatalf("cold worker inbox = %+v, %v", cold, err)
				}
				path := filepath.Join(bootRoot, ".weft", "daemon.db")
				for _, suffix := range []string{"", "-wal", "-shm"} {
					if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
						t.Fatalf("cold inbox touched %s: %v", path+suffix, err)
					}
				}
				id := characterizationSeedEscalation(t, bootRoot, "")
				warm, err := reader.Read(t.Context())
				if err != nil || len(warm.Escalations) != 1 || warm.Escalations[0].ID != id {
					t.Fatalf("later worker inbox = %+v, %v", warm, err)
				}
			}
		})
	}
}

func TestDaemonDependencyResolutionCharacterization_EnqueueAndRemoteClients(t *testing.T) {
	root := characterizationAppIsolation(t)
	for _, canCloud := range []bool{false, true} {
		for _, isCloud := range []bool{false, true} {
			t.Run(fmt.Sprintf("canCloud=%t/isCloudMode=%t", canCloud, isCloud), func(t *testing.T) {
				pm, ownerRouter, ownerTransport := characterizationAppManager(t, "daemon")
				setCharacterizationDaemonFleet(pm, ownerTransport.tag, isCloud)
				transport := ownerTransport
				deps, _ := characterizationBuildAppDeps(t, root, ownerRouter, serviceBundle{})
				enqueuer := deps.LocalEnqueuer
				if isCloud {
					enqueuer = deps.Enqueuer
					if deps.LocalEnqueuer != nil {
						t.Fatal("cloud placement populated local slot")
					}
				} else if deps.Enqueuer != nil {
					t.Fatal("local placement populated remote slot")
				}
				if enqueuer == nil {
					t.Fatal("missing protocol enqueue")
				}
				before := transport.count("enqueue")
				if err := enqueuer.SubmitTask(context.Background(), appAdmissionRequest()); err != nil {
					t.Fatal(err)
				}
				if transport.count("enqueue") != before+1 {
					t.Fatal("enqueue did not reach selected daemon")
				}
				if deps.CostsQuerier == nil || deps.ConsumerLiveness == nil {
					t.Fatal("both modes need costs/liveness")
				}
				if _, err := deps.CostsQuerier.GetCostsSummary(context.Background(), "", "", time.Time{}); err != nil {
					t.Fatal(err)
				}
				if _, err := deps.ConsumerLiveness.LastConsumerPulse(context.Background(), root); err != nil {
					t.Fatal(err)
				}
				gates, hasGateReader := deps.MetricsQuerier.(mcp.GateEvalLister)
				remoteFields := []bool{deps.StatusQuerier != nil, deps.QueueAdmin != nil, deps.MetricsQuerier != nil, hasGateReader, deps.ModelValidator != nil, deps.PatchDownloader != nil}
				for i, present := range remoteFields {
					if present != isCloud {
						t.Fatalf("remote field %d=%t want=%t", i, present, isCloud)
					}
				}
				// The local socket subscriber is deliberately unavailable in
				// this network-free fixture. Only cloud mode adds protocol polling.
				if (deps.EventSubscriber != nil) != isCloud {
					t.Fatalf("protocol event attachment=%t want=%t", deps.EventSubscriber != nil, isCloud)
				}
				if isCloud {
					if _, ok := deps.EventSubscriber.(*mcp.ProtocolEventSubscriber); !ok {
						t.Fatalf("protocol-only event fallback=%T", deps.EventSubscriber)
					}
				}
				if isCloud {
					deps.EventSubscriber.Subscribe("probe")
					select {
					case event := <-deps.EventSubscriber.Events():
						if event.TaskID != "probe" || event.Type != "task.completed" || transport.count("event_poll") == 0 {
							t.Fatalf("remote event=%+v", event)
						}
					case <-time.After(2 * time.Second):
						t.Fatal("remote event provider did not deliver")
					}
					checks := []struct {
						method string
						call   func() error
					}{
						{"status", func() error { _, err := deps.StatusQuerier.GetTaskStatus(context.Background(), "probe"); return err }},
						{"queue", func() error { _, err := deps.QueueAdmin.ListQueuedTasks(context.Background()); return err }},
						{"metrics", func() error {
							_, err := deps.MetricsQuerier.GetOmegaMetrics(context.Background(), time.Time{})
							return err
						}},
						{"gate_evaluations", func() error {
							_, err := gates.ListGateEvaluations(context.Background(), "probe")
							return err
						}},
						{"models", func() error { _, err := deps.ModelValidator.ListAvailableModels(context.Background()); return err }},
						{"patch_download", func() error { _, err := deps.PatchDownloader.Download(context.Background(), "probe"); return err }},
					}
					for _, check := range checks {
						before := transport.count(check.method)
						if err := check.call(); err != nil {
							t.Fatal(err)
						}
						if transport.count(check.method) != before+1 {
							t.Fatalf("%s did not route", check.method)
						}
					}
				}
			})
		}
	}
}

func TestDaemonDependencyResolutionCharacterization_DispatchCollaborators(t *testing.T) {
	root := characterizationAppIsolation(t)
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprintf("router=%t", present), func(t *testing.T) {
			pm, router, transport := characterizationAppManager(t, "daemon")
			if !present {
				router = nil
			}
			var services serviceBundle
			if present {
				var err error
				services, err = initServices(root, &config.Config{Process: "characterization-missing"}, pm, router, process.NewProcessProviderFromMap(nil), nil)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				// The protocol constructors are nil-safe, but today's composition
				// function is not: ResourceRouterAdapter.HasProvider dereferences
				// its nil router. Characterize that actual baseline separately.
				var panicValue any
				func() {
					defer func() { panicValue = recover() }()
					_, _ = initServices(root, &config.Config{Process: "characterization-missing"}, pm, nil, process.NewProcessProviderFromMap(nil), nil)
				}()
				if _, ok := panicValue.(runtime.Error); !ok {
					t.Fatalf("nil-router initServices panic=%v (%T), want runtime.Error", panicValue, panicValue)
				}
				services = serviceBundle{
					dispatchDeps:    mcp.DispatchDeps{Lifecycle: pluginruntime.NewProtocolDispatchLifecycle(nil), Hydrator: pluginruntime.NewProtocolHydrator(nil)},
					sessionBeginner: pluginruntime.NewProtocolWorkSessionBeginner(nil),
					prereqPolicy:    pluginruntime.NewProtocolPrerequisitePolicy(nil),
				}
			}
			deps, _ := characterizationBuildAppDeps(t, root, router, services)
			ports := []bool{services.dispatchDeps.Lifecycle != nil, services.dispatchDeps.Hydrator != nil, services.prereqPolicy != nil, services.sessionBeginner != nil, deps.TaskCreator != nil, deps.WorkflowStartStateResolver != nil}
			for i, attached := range ports {
				if attached != present {
					t.Fatalf("dispatch port %d=%t want=%t", i, attached, present)
				}
			}
			if services.provenanceReporter != nil || services.dispatchDeps.KnowledgeSearch != nil {
				t.Fatal("daemon/auth reachability must not imply provenance/resources")
			}
			if !present {
				return
			}
			ctx := context.Background()
			task, err := services.dispatchDeps.Lifecycle.Get(ctx, "probe")
			if err != nil || task == nil || task.ID != transport.tag {
				t.Fatalf("task=%+v err=%v", task, err)
			}
			quest, err := services.dispatchDeps.Hydrator.Hydrate(ctx, map[string]any{"task_id": "probe"})
			if err != nil || quest == nil {
				t.Fatalf("quest=%+v err=%v", quest, err)
			}
			prerequisite, err := services.prereqPolicy(ctx, mcp.DispatchTask{ID: "probe"}, false)
			if err != nil || prerequisite.Reason != transport.tag {
				t.Fatalf("prereq=%+v err=%v", prerequisite, err)
			}
			session, err := services.sessionBeginner.BeginWorkSession(ctx, mcp.WorkSessionBegin{TaskID: "probe"})
			if err != nil || session == nil || session.ID != transport.tag {
				t.Fatalf("session=%+v err=%v", session, err)
			}
			id, err := deps.TaskCreator.CreateTask(ctx, "container", "title", "body", "priority")
			if err != nil || id != transport.tag {
				t.Fatalf("created=%q err=%v", id, err)
			}
			state, err := deps.WorkflowStartStateResolver.ResolveWorkflowStartState(ctx, mcp.WorkflowStartStateRequest{TaskID: "probe"})
			if err != nil || state.StartState != transport.tag {
				t.Fatalf("start=%+v err=%v", state, err)
			}
			for _, method := range []string{daemon.MethodTaskGet, daemon.MethodHydrateTask, daemon.MethodPrerequisiteCheck, "work_session_begin", daemon.MethodTaskCreate, "workflow_start_state"} {
				if transport.count(method) != 1 {
					t.Fatalf("%s calls=%d", method, transport.count(method))
				}
			}
		})
	}
	// These independent declarations, rather than auth or daemon presence, attach
	// provenance and knowledge. A deliberately absent process avoids gate setup.
	pm, router, _ := characterizationAppManager(t, "daemon", "gates", "patterns", "resources")
	services, err := initServices(root, &config.Config{Process: "characterization-missing"}, pm, router, process.NewProcessProviderFromMap(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if services.provenanceReporter == nil || services.dispatchDeps.KnowledgeSearch == nil {
		t.Fatal("independent provenance/resource declarations did not attach")
	}
}

func TestDaemonDependencyResolutionCharacterization_WorkerComposition(t *testing.T) {
	root := characterizationAppIsolation(t)
	writeDaemonYAML(t, root, "executors:\n  - name: engine\n    adapter: test\n    model: tagged-model\n")
	for _, isCloud := range []bool{false, true} {
		t.Run(fmt.Sprintf("isCloudMode=%t", isCloud), func(t *testing.T) {
			pm, router, transport := characterizationAppManager(t, "daemon")
			setCharacterizationDaemonFleet(pm, transport.tag, isCloud)
			deps, local := characterizationBuildAppDeps(t, root, router, serviceBundle{})
			lister := deps.WorkerLister.(*guardedWorkerLister).lister
			if !isCloud {
				if lister != local || deps.QueueAdmin != nil {
					t.Fatal("local wiring replaced lister or added admin")
				}
			} else {
				if _, ok := lister.(*mcp.CompositeWorkerLister); !ok {
					t.Fatalf("cloud lister=%T", deps.WorkerLister)
				}
				if _, ok := deps.QueueAdmin.(*mcp.ProtocolWorkerQuerier); !ok {
					t.Fatalf("cloud admin=%T", deps.QueueAdmin)
				}
			}
			rows, err := deps.WorkerLister.(mcp.RowLister).ListRows(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			wantIDs := []string{"configured:engine"}
			if isCloud {
				wantIDs = append(wantIDs, transport.tag)
			}
			var ids []string
			for _, row := range rows {
				ids = append(ids, row.Info.WorkerID)
			}
			if !reflect.DeepEqual(ids, wantIDs) {
				t.Fatalf("workers=%v want=%v", ids, wantIDs)
			}
			if rows[0].Source != mcp.SourceConfigured || rows[0].Executor == nil || *rows[0].Executor != (mcp.ExecutorSummary{Name: "engine", Adapter: "test", Model: "tagged-model"}) {
				t.Fatalf("local summary lost: %+v", rows[0])
			}
			if isCloud {
				tasks, err := deps.QueueAdmin.ListQueuedTasks(context.Background())
				if err != nil || len(tasks) != 1 || tasks[0].TaskID != transport.tag {
					t.Fatalf("admin tasks=%+v err=%v", tasks, err)
				}
			}
		})
	}
}

func TestDaemonDependencyResolutionCharacterization_RefreshRetainsStaticDeps(t *testing.T) {
	root := characterizationAppIsolation(t)
	writeDaemonYAML(t, root, "executors:\n  - name: engine\n    adapter: test\n")
	id := characterizationSeedEscalation(t, root, "owner-A-local")
	pm, router, old := characterizationAppManager(t, "daemon")
	snapshot := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatal(err)
	}
	services, err := initServices(root, &config.Config{Process: "characterization-missing"}, pm, router, process.NewProcessProviderFromMap(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	deps, local := characterizationBuildAppDeps(t, root, router, services)
	tool := mcp.NewDaemonToolWithDeps(executor.NewExecutorRegistry(), deps)
	host := &App{pluginManager: pm, componentRouter: router, daemonRouter: router, daemonTool: tool}
	unsubscribe := pm.OnOwnershipChange(func([]plugin.OwnershipChange) { host.refreshPluginTools() })
	defer unsubscribe()
	if state := services.dispatchDeps.Lifecycle.EscalatedState(); state != old.tag {
		t.Fatalf("initial state=%q", state)
	}
	lanes := tool.WorkerLaneSnapshotter()
	warm := lanes.Snapshot(context.Background())
	if !slices.Contains(warm.LocalEngines, "engine") {
		t.Fatalf("initial lanes=%+v", warm)
	}
	counter := tool.EscalationHintCounter()
	if counter == nil {
		t.Fatal("missing hint counter")
	}
	for _, kind := range []string{"no-op", "unrelated", "daemon-owner"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "unrelated" {
				characterizationInsertAppPlugin(pm, "unrelated", plugin.SourceUser, &characterizationAppTransport{tag: "unrelated"}, "unrelated-component")
			}
			var next *characterizationAppTransport
			if kind == "daemon-owner" {
				next = &characterizationAppTransport{tag: "owner-B", source: mcp.SourceRemote}
				characterizationInsertAppPlugin(pm, next.tag, plugin.SourceUser, next, "daemon")
			}
			if _, err := pm.Reconcile(snapshot); err != nil {
				t.Fatal(err)
			}
			if host.DaemonTool() != tool || deps.WorkerLister == nil || local == nil {
				t.Fatal("refresh rebuilt static daemon dependencies")
			}
			if next != nil {
				_, err := deps.EscalationProvider.ListPendingEscalations(context.Background())
				assertCharacterizationRestart(t, err, "owner-A", "owner-B")
				_, err = counter.CountPendingEscalations(context.Background())
				assertCharacterizationRestart(t, err, "owner-A", "owner-B")
				if got := lanes.Snapshot(context.Background()); got.BindingError == "" || !got.Empty() {
					t.Fatalf("stale lanes: %+v", got)
				}
				_, err = services.dispatchDeps.Lifecycle.ProjectProcessNameForTask(context.Background(), "probe")
				assertCharacterizationRestart(t, err, "owner-A", "owner-B")
				err = deps.LocalEnqueuer.SubmitTask(context.Background(), mcp.EnqueueRequest{})
				assertCharacterizationRestart(t, err, "owner-A", "owner-B")
				_, err = deps.WorkerLister.ListWorkers(context.Background())
				assertCharacterizationRestart(t, err, "owner-A", "owner-B")
				req := gomcp.CallToolRequest{}
				req.Params.Arguments = map[string]any{"action": "list_escalations"}
				result, err := tool.Handle(context.Background(), req)
				if err != nil || !result.IsError {
					t.Fatalf("refresh did not refuse tool: %+v %v", result, err)
				}
				if len(next.calls) != 0 {
					t.Fatalf("latched calls reached new owner: %v", next.calls)
				}
				return
			}
			rows, err := deps.EscalationProvider.ListPendingEscalations(context.Background())
			if err != nil || len(rows) != 1 || rows[0].ID != id {
				t.Fatalf("static escalations=%+v err=%v", rows, err)
			}
			req := gomcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"action": "list_escalations"}
			result, callErr := host.DaemonTool().Handle(context.Background(), req)
			if callErr != nil || result == nil || result.IsError || len(result.Content) == 0 {
				t.Fatalf("static tool escalation read result=%+v err=%v", result, callErr)
			}
			text, ok := result.Content[0].(gomcp.TextContent)
			if !ok {
				t.Fatalf("result content=%T", result.Content[0])
			}
			var body struct {
				Escalations []struct {
					ID string `json:"id"`
				} `json:"escalations"`
			}
			if err := json.Unmarshal([]byte(text.Text), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Escalations) != 1 || body.Escalations[0].ID != id {
				t.Fatalf("tool switched static escalation source: %s", text.Text)
			}
			count, err := counter.CountPendingEscalations(context.Background())
			if err != nil || count != 1 {
				t.Fatalf("retained hint count=%d err=%v", count, err)
			}
			if got := lanes.Snapshot(context.Background()); !reflect.DeepEqual(got, warm) {
				t.Fatalf("warm lane cache changed: %+v", got)
			}
			if got := services.dispatchDeps.Lifecycle.EscalatedState(); got != old.tag || old.count(daemon.MethodTaskDispatchConfig) != 1 {
				t.Fatalf("cached lifecycle state=%q calls=%d", got, old.count(daemon.MethodTaskDispatchConfig))
			}
			want := old.tag
			if next != nil {
				want = next.tag
			}
			processName, err := services.dispatchDeps.Lifecycle.ProjectProcessNameForTask(context.Background(), "probe")
			if err != nil || processName != want {
				t.Fatalf("dynamic lifecycle process=%q err=%v want=%q", processName, err, want)
			}
			before := old.count("enqueue")
			if err := deps.LocalEnqueuer.SubmitTask(context.Background(), appAdmissionRequest()); err != nil {
				t.Fatal(err)
			}
			if old.count("enqueue") != before+1 {
				t.Fatal("unchanged binding stopped routing")
			}
		})
	}
}

func setCharacterizationDaemonFleet(pm *plugin.PluginManager, name string, remote bool) {
	mp, _ := pm.GetPlugin(name)
	decls := []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}
	if remote {
		decls = []plugin.CapabilityDecl{{Name: "daemon:worker-fleet", Trust: "cloud"}}
	}
	mp.Discovered.Manifest.Components.Get("daemon").Capabilities = decls
}
func assertCharacterizationRestart(t *testing.T, err error, old, next string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected restart refusal")
	}
	for _, part := range []string{"surface", old, next, "restart the daemon"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("refusal %v lacks %s", err, part)
		}
	}
}
