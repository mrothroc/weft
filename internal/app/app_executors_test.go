package app

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/config"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type testTaskCreator struct{}

func (testTaskCreator) CreateTask(_ context.Context, projectID, title, description, priority string) (string, error) {
	return "task-plugin-route", nil
}

type daemonEnvelopeErrorTransport struct {
	embedded *plugin.EmbeddedTransport
}

func (t daemonEnvelopeErrorTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	resp, err := t.embedded.Send(ctx, req)
	if err == nil {
		return resp, nil
	}

	var protoErr *plugin.ProtocolError
	if !errors.As(err, &protoErr) {
		return nil, err
	}
	return &plugin.Response{
		Type:      plugin.TypeResponse,
		RequestID: req.RequestID,
		Error:     protoErr,
	}, nil
}

func (daemonEnvelopeErrorTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (daemonEnvelopeErrorTransport) Close() error { return nil }

func TestDaemonEnqueueRoutesThroughPluginDaemon(t *testing.T) {
	// Recording daemon.enqueue handler standing in for the plugin process.
	// The wire request the host adapter emits is asserted below; the
	// plugin-side handler behavior (task_queue row insert) is covered by
	// plugins/weft-local/plugin_test.go's daemon enqueue round-trip.
	var mu sync.Mutex
	var received []json.RawMessage

	root := t.TempDir()
	provider, store := journalAppProvider(t, root)
	journalSeedTask(t, store, "task-plugin-route")
	transport := plugin.NewEmbeddedTransport()
	methods := append(daemonproto.DispatchLifecycleMethods(), daemonproto.MethodDispatchLifecycleContract, hostproto.MethodRunContract, hostproto.MethodEnqueue)
	for _, method := range methods {
		if err := transport.RegisterHandler("daemon", method, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			if method == hostproto.MethodEnqueue {
				mu.Lock()
				received = append(received, append(json.RawMessage(nil), params...))
				mu.Unlock()
			}
			return provider.HandleComponentRequest(ctx, "daemon", method, params)
		}); err != nil {
			t.Fatal(err)
		}
	}

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "weft-local", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}}})}},
		Transport:   transport,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := plugin.NewComponentRouter(pm)

	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("test", func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		return nil, nil
	})
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{
		Name:          "claude",
		Adapter:       "test",
		MaxConcurrent: 1,
	}}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	tool := mcp.NewDaemonToolWithDeps(registry, mcp.DaemonToolDeps{
		ProjectRoot:   root,
		LocalEnqueuer: mcp.NewProtocolEnqueuer(newDaemonInvoke(router), registry.RegisteredNames),
		TaskCreator:   testTaskCreator{},
	})

	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{
		"action":     "enqueue",
		"prompt":     "route this through the plugin daemon",
		"project_id": "project-1",
		"executor":   "claude",
	}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if result.IsError {
		t.Fatalf("daemon returned error: %#v", result.Content)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 {
		t.Fatalf("daemon.enqueue handler called %d times, want 1", len(received))
	}
	var wire struct {
		Request struct {
			TaskID string `json:"task_id"`
		} `json:"request"`
		AvailableExecutors []string `json:"available_executors"`
	}
	if err := json.Unmarshal(received[0], &wire); err != nil {
		t.Fatalf("unmarshal wire request: %v", err)
	}
	if wire.Request.TaskID != "task-plugin-route" {
		t.Fatalf("wire request.task_id = %q, want %q", wire.Request.TaskID, "task-plugin-route")
	}
	if len(wire.AvailableExecutors) == 0 {
		t.Fatal("wire request missing available_executors")
	}
}

func TestNewDaemonInvokePreservesProtocolErrorEnvelope(t *testing.T) {
	transport := plugin.NewEmbeddedTransport()
	if err := transport.RegisterHandler("daemon", "test_error", func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		return nil, &plugin.ProtocolError{
			Code:    "DAEMON_TEST_CODE",
			Message: "daemon method rejected",
		}
	}); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "weft-local", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}}})}},
		Transport:   daemonEnvelopeErrorTransport{embedded: transport},
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := plugin.NewComponentRouter(pm)

	_, err := newDaemonInvoke(router)(context.Background(), "test_error", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("newDaemonInvoke returned nil error")
	}

	var protoErr *plugin.ProtocolError
	if !errors.As(err, &protoErr) {
		t.Fatalf("error = %T %v, want *plugin.ProtocolError", err, err)
	}
	if protoErr.Code != "DAEMON_TEST_CODE" {
		t.Fatalf("protocol error code = %q, want %q", protoErr.Code, "DAEMON_TEST_CODE")
	}
}

func TestInitExecutors_CloudModeSkipsLocalEnqueuer(t *testing.T) {
	tmpDir := t.TempDir()
	pm, router, tr := characterizationAppManager(t, "daemon")
	setCharacterizationDaemonFleet(pm, tr.tag, true)
	tool := initExecutors(tmpDir, "", mcp.DispatchDeps{}, nil, nil, nil, router, nil, nil, runtimepath.Capture()).daemon
	if tool == nil {
		t.Fatal("initExecutors returned nil tool")
	}
	if !reflect.ValueOf(tool).Elem().FieldByName("dispatch").FieldByName("localEnqueuer").IsNil() {
		t.Fatal("localEnqueuer should be nil in cloud mode")
	}
}

func TestInitExecutors_CloudModeUsesPluginDaemonEnqueuerWithoutAuthClient(t *testing.T) {
	tmpDir := t.TempDir()

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("remote-plugin", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "remote-plugin", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-fleet", Trust: "cloud"}}}})}},
		Transport:   plugin.NewEmbeddedTransport(),
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := plugin.NewComponentRouter(pm)

	tool := initExecutors(tmpDir, "", mcp.DispatchDeps{}, nil, nil, nil, router, nil, nil, runtimepath.Capture()).daemon
	if tool == nil {
		t.Fatal("initExecutors returned nil tool")
	}
	value := reflect.ValueOf(tool).Elem()
	dispatch := value.FieldByName("dispatch")
	if dispatch.FieldByName("enqueuer").IsNil() {
		t.Fatal("cloud mode should use the daemon plugin as the remote enqueuer")
	}
	if !dispatch.FieldByName("localEnqueuer").IsNil() {
		t.Fatal("cloud mode should not wire the daemon plugin as a local enqueuer")
	}
	// With a daemon provider present, the cloud query/admin deps are wired over
	// the daemon component (protocol-backed), independent of the core auth
	// client (auth + tenant scoping happen plugin-side). The status querier must
	// therefore be present (protocol-backed), not nil.
	if value.FieldByName("queue").FieldByName("statusQuerier").IsNil() {
		t.Fatal("cloud mode with a daemon plugin should wire the protocol-backed status querier")
	}
}

func TestInitExecutors_WiresProtocolTaskCreatorWhenSDLCEnabled(t *testing.T) {
	tmpDir := t.TempDir()

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "weft-local", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}}})}},
		Transport:   plugin.NewEmbeddedTransport(),
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := plugin.NewComponentRouter(pm)

	tool := initExecutors(tmpDir, "", mcp.DispatchDeps{}, nil, nil, nil, router, nil, nil, runtimepath.Capture()).daemon
	if tool == nil {
		t.Fatal("initExecutors returned nil tool")
	}
	value := reflect.ValueOf(tool).Elem()
	if value.FieldByName("dispatch").FieldByName("taskCreator").IsNil() {
		t.Fatal("taskCreator should be configured when SDLC daemon routing is active")
	}
}

func TestInitExecutors_WiresTaskCreatorWhenGatesDisabled(t *testing.T) {
	tmpDir := t.TempDir()
	// Cloud-mode shape: a daemon-serving plugin with NO gates/patterns
	// components. In production this yields gatesDisabled=true. The former
	// guard (!gatesDisabled && router != nil) left TaskCreator nil here, so
	// `tasks dispatch --prompt` failed with "adhoc enqueue requires task
	// creator (not configured)". TaskCreator is a dispatch essential wired
	// on router presence, not gate availability.
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("cloud-daemon", &plugin.ManagedPlugin{
		Transport:   plugin.NewEmbeddedTransport(),
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := plugin.NewComponentRouter(pm)

	tool := initExecutors(tmpDir, "", mcp.DispatchDeps{}, nil, nil, nil, router, nil, nil, runtimepath.Capture()).daemon
	if tool == nil {
		t.Fatal("initExecutors returned nil tool")
	}
	value := reflect.ValueOf(tool).Elem()
	if value.FieldByName("dispatch").FieldByName("taskCreator").IsNil() {
		t.Fatal("taskCreator should be wired on router presence even with gates disabled (cloud-mode regression)")
	}
}

// TestInitExecutors_LocalDaemonProviderDoesNotWireC2Clients guards the
// regression where the C2-only query/admin clients (status/workers/queue/
// metrics/models) were wired against ANY daemon provider. The bundled
// weft-local daemon provider serves ONLY `enqueue`; routing daemon/status or
// daemon/models to it would surface a plugin METHOD_NOT_SUPPORTED (breaking
// local `daemon action=enqueue model=...` and `weft tasks watch`). In local
// mode (isCloudMode=false) these clients must stay nil even though a daemon
// provider is present.
func TestInitExecutors_LocalDaemonProviderDoesNotWireC2Clients(t *testing.T) {
	tmpDir := t.TempDir()

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "weft-local", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}}})}},
		Transport:   plugin.NewEmbeddedTransport(),
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := plugin.NewComponentRouter(pm)

	// canCloud=false, isCloudMode=false: a local daemon provider only.
	tool := initExecutors(tmpDir, "", mcp.DispatchDeps{}, nil, nil, nil, router, nil, nil, runtimepath.Capture()).daemon
	if tool == nil {
		t.Fatal("initExecutors returned nil tool")
	}
	value := reflect.ValueOf(tool).Elem()
	if !value.FieldByName("queue").FieldByName("statusQuerier").IsNil() {
		t.Fatal("local daemon provider must NOT wire the C2-only status querier")
	}
	if !value.FieldByName("observe").FieldByName("metricsQuerier").IsNil() {
		t.Fatal("local daemon provider must NOT wire the C2-only metrics querier")
	}
	// Event streaming + patch download are C2-only daemon methods. In local
	// mode the patch downloader must stay nil and the event subscriber must be
	// the local socket subscriber only (never the C2 protocol subscriber).
	if !value.FieldByName("result").FieldByName("patchDownloader").IsNil() {
		t.Fatal("local daemon provider must NOT wire the C2-only patch downloader")
	}
	// The local enqueuer IS wired over the protocol (weft-local serves enqueue).
	if value.FieldByName("dispatch").FieldByName("localEnqueuer").IsNil() {
		t.Fatal("local daemon provider should wire the protocol enqueuer as the local enqueuer")
	}
}

// TestInitExecutors_CloudModeRoutesEventAndPatchThroughPluginFixture proves the
// AC: with a cloud-capable daemon provider, event streaming and patch download
// route over the daemon stdio component (host -> stdio -> plugin), replacing the
// removed no-provider HTTP fallback. The plugin fixture is a real
// plugin.ComponentRouter over an embedded transport that serves the daemon
// `status` and `patch_download` methods; the round-trip proves the host routes
// patch download through the plugin (no direct C2 HTTP client in core).
func TestInitExecutors_CloudModeRoutesEventAndPatchThroughPluginFixture(t *testing.T) {
	tmpDir := t.TempDir()

	var mu sync.Mutex
	var patchCalls int

	transport := plugin.NewEmbeddedTransport()
	if err := transport.RegisterHandler("daemon", "status", func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"task_id":"task-1","status":"completed","output":"ok"}`), nil
	}); err != nil {
		t.Fatalf("RegisterHandler status: %v", err)
	}
	if err := transport.RegisterHandler("daemon", "patch_download", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		mu.Lock()
		patchCalls++
		mu.Unlock()
		// Mirror the protocol patchDownloadResult wire shape; patch_content is
		// base64 (encoding/json encodes []byte as base64) supplied via Marshal.
		result, err := json.Marshal(map[string]any{
			"available":     true,
			"patch_content": []byte("diff --git a/x b/x\n+y\n"),
			"stat_summary":  " x | 1 +",
			"object_path":   "obj.patch",
		})
		if err != nil {
			return nil, err
		}
		return result, nil
	}); err != nil {
		t.Fatalf("RegisterHandler patch_download: %v", err)
	}

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("cloud-plugin", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "cloud-plugin", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-fleet", Trust: "cloud"}}}})}},
		Transport:   transport,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := plugin.NewComponentRouter(pm)

	// canCloud=true, isCloudMode=true: a C2-capable daemon provider.
	tool := initExecutors(tmpDir, "", mcp.DispatchDeps{}, nil, nil, nil, router, nil, nil, runtimepath.Capture()).daemon
	if tool == nil {
		t.Fatal("initExecutors returned nil tool")
	}

	value := reflect.ValueOf(tool).Elem()
	if value.FieldByName("result").FieldByName("patchDownloader").IsNil() {
		t.Fatal("cloud mode should wire the protocol-backed patch downloader")
	}
	if value.FieldByName("observe").FieldByName("eventSubscriber").IsNil() {
		t.Fatal("cloud mode should wire an event subscriber (composite local + protocol)")
	}

	// Round-trip the daemon result action; it must reach the plugin fixture's
	// patch_download handler and surface the patch content.
	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{
		"action":  "result",
		"task_id": "task-1",
	}
	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if result.IsError {
		t.Fatalf("daemon result returned error: %#v", result.Content)
	}

	mu.Lock()
	calls := patchCalls
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("patch_download handler called %d times, want 1", calls)
	}

	payload := toolResultText(t, result)
	if !strings.Contains(payload, "diff --git") {
		t.Fatalf("daemon result missing routed patch content: %s", payload)
	}
}

// toolResultText extracts the text payload from an MCP tool result.
func toolResultText(t *testing.T, result *gomcp.CallToolResult) string {
	t.Helper()
	var b strings.Builder
	for _, c := range result.Content {
		if tc, ok := c.(gomcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// TestBuildExecutorRegistry_RegistersBuiltinsViaSharedPath verifies the app
// registry resolves the same builtin adapter set as the daemon worker
// registry (both construct through builtins.Register) and that the default
// executor profiles load. appLookPath stubbing makes codex/opencode/pi
// register without the real binaries on PATH.
func TestBuildExecutorRegistry_RegistersBuiltinsViaSharedPath(t *testing.T) {
	origLookPath := appLookPath
	appLookPath = func(name string) (string, error) {
		return "/stub/" + name, nil
	}
	t.Cleanup(func() { appLookPath = origLookPath })

	registry := mustExecutorRegistry(t)

	names := registry.RegisteredNames()
	sort.Strings(names)
	want := []string{"claude", "codex", "opencode", "pi"}
	if len(names) != len(want) {
		t.Fatalf("registered %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("registered %v, want %v", names, want)
		}
	}

	// The claude default profile must load (fail-fast path) and the
	// model override path must produce a claude executor.
	if _, err := registry.Create("claude", "claude-opus-5"); err != nil {
		t.Fatalf("Create(claude): %v", err)
	}

	// Profiles flow through to executor info.
	for _, info := range registry.List() {
		if info.Name == "claude" && (info.Profile == nil || info.Profile.Provider != "anthropic") {
			t.Errorf("claude profile missing or wrong: %+v", info.Profile)
		}
	}
}

// TestInitServices_WiresDispatchHydrationWhenGatesDisabled is the primary
// regression guard for the dispatch nil-Hydrator panic + process-name
// mis-routing. The dispatch hydrator and dispatch lifecycle route
// over the plugin daemon protocol (hydrate_task, task_project_process_name) — they
// are dispatch essentials, NOT gate collaborators. They were formerly constructed
// only when gates were active (!gatesDisabled). In cloud mode the installed cloud
// plugin serves gates remotely and declares no local gates/patterns components, so
// gatesDisabled=true left BOTH collaborators nil: the task-id enqueue path then
// SIGSEGV'd on the nil Hydrator, and workflow resolution fell through to the global
// default instead of routing task_project_process_name to the cloud daemon.
//
// This test pins the fix: with a daemon-serving plugin present but NO gates/patterns
// components (gatesDisabled=true), initServices must still wire a non-nil Hydrator
// and Lifecycle so dispatch hydrates and resolves the project workflow.
func TestInitServices_WiresDispatchHydrationWhenGatesDisabled(t *testing.T) {
	isolateAppProcessDiscovery(t)
	projectRoot := t.TempDir()

	pm := plugin.NewPluginManager()
	// A daemon-only plugin: serves the dispatch daemon protocol, but declares no
	// gates/patterns components — the cloud-mode shape that produced the bug.
	pm.InsertTestPlugin("cloud-daemon", &plugin.ManagedPlugin{
		Transport:   plugin.NewEmbeddedTransport(),
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	componentRouter := plugin.NewComponentRouter(pm)

	sb, err := initServices(projectRoot, &config.Config{}, pm, componentRouter, discoverAppTestProvider(t, projectRoot), nil)
	if err != nil {
		t.Fatalf("initServices: %v", err)
	}

	// Precondition: gates really are disabled (no gates/patterns provider), so this
	// test exercises exactly the branch the bug lived in. Observe the condition
	// directly via hasActivePluginComponents: prereqPolicy is no longer a proxy for
	// it (the dispatch prerequisite policy is now wired on router presence, so it is
	// non-nil even when gates are disabled), and serviceBundle no longer carries a
	// gatesDisabled field.
	if hasActivePluginComponents(pm, plugin.DisabledSetFromConfig((&config.Config{}).PluginsDisabled), "gates", "patterns") {
		t.Fatal("expected gates disabled (no gates/patterns provider) for a daemon-only plugin with no gates/patterns components")
	}
	// The fix: dispatch hydration collaborators are wired on router presence, not
	// on gate availability.
	if sb.dispatchDeps.Hydrator == nil {
		t.Fatal("dispatchDeps.Hydrator is nil with gates disabled — task-id dispatch would panic (regression)")
	}
	if sb.dispatchDeps.Lifecycle == nil {
		t.Fatal("dispatchDeps.Lifecycle is nil with gates disabled — workflow resolution would bypass the daemon provider (regression)")
	}
}

// TestInitServices_WiresPrerequisitePolicyWhenGatesDisabled is the primary
// regression guard for the cloud-mode dispatch FAIL-OPEN. The dispatch
// prerequisite policy routes over the plugin daemon protocol
// (prerequisite_check) — it is a dispatch essential, NOT a gate collaborator.
// It was formerly constructed only when gates were active (!gatesDisabled). In
// cloud mode the installed cloud plugin serves gates remotely and declares no
// local gates/patterns components, so gatesDisabled=true left prereqPolicy nil:
// the enqueue path then SKIPPED prerequisite enforcement entirely (a needs_design
// task could dispatch without an approved design). With the enqueue fail-closed
// guard, a nil policy instead REJECTS every cloud-mode task-id dispatch.
//
// This test pins the fix: with a daemon-serving plugin present but NO
// gates/patterns components (gatesDisabled=true), initServices must wire a
// non-nil prereqPolicy (so enforcement actually runs against the cloud daemon's
// real prerequisite_check handler) and a non-nil sessionBeginner (so the
// dispatch audit trail is recorded in cloud mode too). Both route on daemon
// reachability (router presence), not gate availability.
func TestInitServices_WiresPrerequisitePolicyWhenGatesDisabled(t *testing.T) {
	isolateAppProcessDiscovery(t)
	projectRoot := t.TempDir()

	pm := plugin.NewPluginManager()
	// A daemon-only plugin: serves the dispatch daemon protocol, but declares no
	// gates/patterns components — the cloud-mode shape (gatesDisabled=true).
	pm.InsertTestPlugin("cloud-daemon", &plugin.ManagedPlugin{
		Transport:   plugin.NewEmbeddedTransport(),
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	componentRouter := plugin.NewComponentRouter(pm)

	sb, err := initServices(projectRoot, &config.Config{}, pm, componentRouter, discoverAppTestProvider(t, projectRoot), nil)
	if err != nil {
		t.Fatalf("initServices: %v", err)
	}

	// Precondition: gates really are disabled (no gates/patterns provider), so this
	// test exercises exactly the cloud-mode branch the fail-open lived in. Observe
	// the condition via hasActivePluginComponents rather than the (now non-nil)
	// prereqPolicy or a serviceBundle field — the whole point of this fix is that
	// prereqPolicy is non-nil in the gates-disabled path.
	if hasActivePluginComponents(pm, plugin.DisabledSetFromConfig((&config.Config{}).PluginsDisabled), "gates", "patterns") {
		t.Fatal("expected gates disabled (no gates/patterns provider) for a daemon-only plugin with no gates/patterns components")
	}
	// The fix: the dispatch prerequisite policy is wired on router presence, not
	// gate availability, so enforcement runs in cloud mode instead of being
	// silently skipped (fail-open) or, under the enqueue fail-closed guard,
	// rejecting every existing-task dispatch.
	if sb.prereqPolicy == nil {
		t.Fatal("prereqPolicy is nil with gates disabled — cloud-mode dispatch would skip prerequisite enforcement (fail-open) or be rejected outright (regression)")
	}
	// The coupled dispatch collaborator: the work-session beginner records the
	// dispatch audit trail. Nil in cloud mode dropped that trail; wire it on
	// router presence like the other dispatch essentials.
	if sb.sessionBeginner == nil {
		t.Fatal("sessionBeginner is nil with gates disabled — cloud-mode dispatch would omit the work-session audit trail (regression)")
	}
}
