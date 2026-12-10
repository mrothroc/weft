package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/fixture"
)

func TestAppNew_UsesPluginSnapshotAPIURLForCodeReviewGate(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())

	projectRoot := t.TempDir()
	writeMockCloudReviewPlugin(t, projectRoot)

	resolved := &config.ResolvedConfig{
		Config:      &config.Config{},
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
	}
	app, err := New(filepath.Join(projectRoot, "weft-test.db"), projectRoot, resolved, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	defer func() { _ = app.Close() }()

	if !app.CapabilityRegistry().Has("review:code") {
		t.Fatal("review:code capability was not registered")
	}
	if !app.HasCodeReviewProvider() {
		t.Fatal("code review provider should be active when plugin manifest resolves auth.api_url")
	}
}

func TestResolvedAppAPIURLPreservesExplicitEmptySnapshot(t *testing.T) {
	snapshot := coreplugin.NewConfigSnapshot(map[string]string{"auth.api_url": ""}, nil)
	if got := resolvedAppAPIURL("", snapshot); got != "" {
		t.Fatalf("resolvedAppAPIURL() = %q, want explicit empty", got)
	}
}

func TestInitServices_CodeGateSurvivesUnavailableCloudPatternProvider(t *testing.T) {
	isolateAppProcessDiscovery(t)
	projectRoot := t.TempDir()

	pluginMgr := plugin.NewPluginManager()
	loadAppTestPatternPlugin(t, pluginMgr, "weft-local")
	pluginMgr.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name:      "example-cloud",
			Version:   "0.1.0",
			Transport: "stdio",
			Binary:    "example-cloud",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"review": &plugin.Component{
					Enabled:          true,
					HandlesGateTypes: []string{"code_review"},
					Config: map[string]any{"review_kind_by_type": map[string][]string{
						"code":        {"change"},
						"code_review": {"change"},
					}},
				},
				"patterns": &plugin.Component{
					Enabled:      true,
					ActivateWhen: map[string]interface{}{},
					Config: map[string]any{
						"processes": []any{fixture.DeliveryProcessName},
					},
				},
			}),
		},
		Source: plugin.SourceProject,
	}, unavailableAppPatternTransport{})
	if _, err := pluginMgr.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	componentRouter := plugin.NewComponentRouter(pluginMgr)
	// Precedence-only contract (the precedence-only release): the cloud plugin
	// (SourceProject) declares patterns enabled and therefore OWNS the patterns
	// component in every mode — its activate_when=mode:cloud no longer gates
	// eligibility. Its transport is the unavailable stub, but process loading is
	// independent of that live route and resolves the bundled "default"
	// workflow, so the orchestrator (and code-review gate runtime) is still wired.
	sb, err := initServices(
		projectRoot,
		&config.Config{},
		pluginMgr,
		componentRouter,
		discoverAppTestProvider(t, projectRoot), nil,
	)

	if err != nil {
		t.Fatalf("initServices: %v", err)
	}

	// hasCodeReviewGate is set to (orchestrator != nil) inside
	// initServices, so it doubles as the "orchestrator was constructed"
	// signal now that the serviceBundle no longer carries the raw orch
	// field (its only consumer, initExecutors' orch param, was removed).
	if !sb.hasCodeReviewGate {
		t.Fatal("orchestrator should fall back to the embedded default process (and code review gate runtime should be wired) when the owning cloud patterns provider is unavailable")
	}
}

func TestInitServices_LocalModeWiresCodeReviewGateRuntime(t *testing.T) {
	isolateAppProcessDiscovery(t)
	projectRoot := t.TempDir()

	pluginMgr := plugin.NewPluginManager()
	loadAppTestPatternPlugin(t, pluginMgr, "weft-local")

	componentRouter := plugin.NewComponentRouter(pluginMgr)
	sb, err := initServices(
		projectRoot,
		&config.Config{Process: "software-engineering"},
		pluginMgr,
		componentRouter,
		discoverAppTestProvider(t, projectRoot), nil,
	)

	if err != nil {
		t.Fatalf("initServices: %v", err)
	}

	// hasCodeReviewGate mirrors (orchestrator != nil); see the sibling
	// test above for why the raw orch field was removed.
	if !sb.hasCodeReviewGate {
		t.Fatal("orchestrator should be available (and code review gate runtime wired) in local mode")
	}
}

func TestInitServices_ProcessProviderAdvertisesOnlyServablePatterns(t *testing.T) {
	isolateAppProcessDiscovery(t)
	projectRoot := t.TempDir()
	const processName = "software-engineering"

	pluginMgr := plugin.NewPluginManager()
	loadAppTestPatternPlugin(t, pluginMgr, "weft-local")
	pluginMgr.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name:      "example-cloud",
			Version:   "0.1.0",
			Transport: "stdio",
			Binary:    "example-cloud",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"patterns": {
					Enabled: true,
					Config: map[string]any{
						"processes": []any{processName},
					},
				},
			}),
		},
		Source: plugin.SourceProject,
	}, unavailableAppPatternTransport{})
	if _, err := pluginMgr.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	provider, err := plugin.DiscoverBundledProcessProviderExcluding(projectRoot, nil)
	if err != nil {
		t.Fatalf("DiscoverBundledProcessProviderExcluding: %v", err)
	}
	if provider == nil {
		t.Fatal("DiscoverBundledProcessProviderExcluding returned a nil provider")
	}
	names, err := provider.ListPatterns(context.Background())
	if err != nil {
		t.Fatalf("ListPatterns: %v", err)
	}
	foundConfiguredProcess := false
	for _, name := range names {
		if name == processName {
			foundConfiguredProcess = true
		}
		if _, err := provider.GetPattern(context.Background(), name); err != nil {
			t.Errorf("GetPattern(%q), advertised by the service process provider: %v", name, err)
		}
	}
	if !foundConfiguredProcess {
		t.Fatalf("ListPatterns = %v, want %q for the wiring regression", names, processName)
	}

	// The active router advertises processName in its manifest but cannot serve
	// it at runtime. Successful construction proves initServices used the
	// self-consistent bundled provider checked above independently of the
	// unavailable patterns transport.
	sb, err := initServices(
		projectRoot,
		&config.Config{Process: processName},
		pluginMgr,
		plugin.NewComponentRouter(pluginMgr),
		discoverAppTestProvider(t, projectRoot), nil,
	)
	if err != nil {
		t.Fatalf("initServices: %v", err)
	}
	if !sb.hasCodeReviewGate {
		t.Fatal("orchestrator was not constructed from the servable bundled process provider")
	}
}

type unavailableAppPatternTransport struct{}

func (unavailableAppPatternTransport) Send(context.Context, *plugin.Request) (*plugin.Response, error) {
	return nil, &plugin.ProtocolError{Code: "COMPONENT_NOT_AVAILABLE", Message: "component \"patterns\" is not available"}
}

func (unavailableAppPatternTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (unavailableAppPatternTransport) Close() error { return nil }

func writeMockCloudReviewPlugin(t *testing.T, projectRoot string) {
	t.Helper()

	pluginDir := filepath.Join(projectRoot, ".weft", "plugins", "example-cloud")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}

	manifest := `name: example-cloud
version: 1.0.0
description: Mock cloud review plugin
transport: http
endpoint: http://127.0.0.1:1
components:
  auth:
    enabled: true
    activate_when:
      mode: [local, cloud]
    config:
      api_url: https://api.wefthq.com
  review:
    enabled: true
    activate_when:
      mode: [local, cloud]
    handles_gate_types:
      - code_review
    config:
      review_kind_by_type:
        code: [change]
        code_review: [change]
    capabilities:
      - name: review:code
        category: review
        trust: cloud
        label: Code sent to cloud review service
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

func TestAppRunCodeReviewSendsReviewKind(t *testing.T) {
	manager := plugin.NewPluginManager()
	t.Cleanup(func() { _ = manager.Close() })
	transport := plugin.NewEmbeddedTransport()
	var captured map[string]json.RawMessage
	if err := transport.RegisterHandler("review", "evaluate", func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if err := json.Unmarshal(raw, &captured); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"gate_name":"code_review","passed":true}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest([]byte(`
name: inline-fixture
version: "1"
transport: stdio
binary: fixture
components:
  review:
    enabled: true
    handles_gate_types: [code_review]
    config: {review_kind_by_type: {code_review: [change], code: [change]}}
`))
	if err != nil {
		t.Fatal(err)
	}
	manager.LoadEmbeddedWithTransport(manifest, transport)
	a := &App{componentRouter: plugin.NewComponentRouter(manager), hasCodeReviewGate: true}
	if _, err := a.RunCodeReview(t.Context(), json.RawMessage(`{"path":"sample.go"}`), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if string(captured["review_kind"]) != `"change"` || string(captured["type"]) != `"code"` {
		t.Fatalf("inline code review frame = %v", captured)
	}
}
