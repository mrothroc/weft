package app

import (
	"context"
	"encoding/json"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func testDaemonBindingRefresh(t *testing.T, kind string) {
	t.Helper()
	root := characterizationAppIsolation(t)
	writeDaemonYAML(t, root, "executors:\n  - name: engine\n    adapter: test\n")
	characterizationSeedEscalation(t, root, "original-escalation")
	remote := kind == "worker-inventory owner"
	pm, router, old := bindingFixture(t, root, remote)
	snapshot := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatal(err)
	}
	b := resolveBindingFixture(t, root, router)
	tool := mcp.NewDaemonToolWithDeps(executor.NewExecutorRegistry(), b.Deps)
	host := &App{pluginManager: pm, componentRouter: router, daemonRouter: b.Router, daemonTool: tool}
	unlisten := pm.OnOwnershipChange(func([]plugin.OwnershipChange) { host.refreshPluginTools() })
	defer unlisten()
	lanes := tool.WorkerLaneSnapshotter()
	warm := lanes.Snapshot(context.Background())
	if warm.Empty() || warm.BindingError != "" {
		t.Fatalf("warm lanes=%+v", warm)
	}
	counter := tool.EscalationHintCounter()
	if counter == nil {
		t.Fatal("missing retained counter")
	}
	_, _ = counter.CountPendingEscalations(context.Background())
	state := b.Deps.DispatchDeps.Lifecycle.EscalatedState()
	if state != old.tag {
		t.Fatalf("warm lifecycle=%s", state)
	}
	positive := kind == "escalation owner" || kind == "worker-inventory owner"
	var next *characterizationAppTransport
	if positive {
		next = &characterizationAppTransport{tag: "owner-B"}
		characterizationInsertAppPlugin(pm, next.tag, plugin.SourceUser, next, "daemon")
		setCharacterizationDaemonFleet(pm, next.tag, remote)
	} else if kind == "unrelated refresh" {
		characterizationInsertAppPlugin(pm, "unrelated", plugin.SourceUser, &characterizationAppTransport{tag: "unrelated"}, "unrelated-component")
	}
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatal(err)
	}
	host.refreshPluginTools()
	if !positive {
		if err := b.Router.ValidateBindings("negative latch"); err != nil {
			t.Fatal(err)
		}
		if got := lanes.Snapshot(context.Background()); got.BindingError != "" || got.Empty() {
			t.Fatalf("negative latch=%+v", got)
		}
		if _, err := b.Deps.WorkerLister.ListWorkers(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := b.Deps.DispatchDeps.Lifecycle.EscalatedState(); got != state {
			t.Fatalf("unchanged cache=%s", got)
		}
		invoke := newDaemonInvoke(b.Router)
		if _, err := invoke(context.Background(), daemon.MethodTaskGet, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		if !remote {
			if count, err := counter.CountPendingEscalations(context.Background()); err != nil || count != 1 {
				t.Fatalf("negative counter=%d %v", count, err)
			}
		}
		return
	}
	assertCharacterizationRestart(t, b.Router.ValidateBindings("next call"), old.tag, next.tag)
	_, err := b.Deps.EscalationProvider.ListPendingEscalations(context.Background())
	assertCharacterizationRestart(t, err, old.tag, next.tag)
	_, err = b.Deps.EscalationProvider.ResolveEscalation(context.Background(), "original-escalation", "yes", "operator")
	assertCharacterizationRestart(t, err, old.tag, next.tag)
	_, err = counter.CountPendingEscalations(context.Background())
	assertCharacterizationRestart(t, err, old.tag, next.tag)
	_, err = b.Deps.WorkerLister.ListWorkers(context.Background())
	assertCharacterizationRestart(t, err, old.tag, next.tag)
	if got := lanes.Snapshot(context.Background()); got.BindingError == "" || !got.Empty() {
		t.Fatalf("cached stale lanes=%+v", got)
	}
	if state := b.Deps.DispatchDeps.Lifecycle.EscalatedState(); state != "" {
		t.Fatalf("cached stale status=%s", state)
	}
	_, err = b.Deps.DispatchDeps.Lifecycle.Get(context.Background(), "probe")
	assertCharacterizationRestart(t, err, old.tag, next.tag)
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": "list", "view": "execution"}
	result, err := mcp.NewWorkerToolWithDeps(nil, b.Deps, nil).Handle(context.Background(), req)
	if err != nil || !result.IsError {
		t.Fatalf("tool refresh result=%+v %v", result, err)
	}
	if len(next.calls) != 0 {
		t.Fatalf("latched call reached next owner=%v", next.calls)
	}
}

func TestDaemonBindingsRefreshVariants(t *testing.T) {
	for _, kind := range []string{"remove-restore", "declaration-change", "same-name-replacement", "selected-failed-reload", "selected-successful-reload", "unrelated-reload"} {
		t.Run(kind, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			pm, router, old := bindingFixture(t, root, false)
			selected, _ := pm.GetPlugin(old.tag)
			if kind == "selected-failed-reload" || kind == "selected-successful-reload" {
				selected.Discovered.Source = plugin.SourceUser
			}
			snapshot := coreplugin.NewConfigSnapshot(nil, nil)
			if _, err := pm.Reconcile(snapshot); err != nil {
				t.Fatal(err)
			}
			b := resolveBindingFixture(t, root, router)
			host := &App{pluginManager: pm, componentRouter: router, daemonRouter: b.Router}
			switch kind {
			case "remove-restore":
				selected.Discovered.Manifest.Components.Get("daemon").Enabled = false
				if _, err := pm.Reconcile(snapshot); err != nil {
					t.Fatal(err)
				}
				host.refreshPluginTools()
				selected.Discovered.Manifest.Components.Get("daemon").Enabled = true
				if _, err := pm.Reconcile(snapshot); err != nil {
					t.Fatal(err)
				}
			case "declaration-change":
				setCharacterizationDaemonFleet(pm, old.tag, true)
				if _, err := pm.Reconcile(snapshot); err != nil {
					t.Fatal(err)
				}
				host.refreshPluginTools()
			case "same-name-replacement":
				replacement := &characterizationAppTransport{tag: old.tag}
				characterizationInsertAppPlugin(pm, old.tag, plugin.SourceBundled, replacement, "daemon")
				if _, err := pm.Reconcile(snapshot); err != nil {
					t.Fatal(err)
				}
				host.refreshPluginTools()
			case "selected-failed-reload":
				if _, err := host.ReloadPlugin(old.tag); err == nil {
					t.Fatal("missing disk manifest reload unexpectedly succeeded")
				}
			case "selected-successful-reload", "unrelated-reload":
				name := old.tag
				if kind == "unrelated-reload" {
					name = "unrelated"
					characterizationInsertAppPlugin(pm, name, plugin.SourceUser, &characterizationAppTransport{tag: name}, "unrelated-component")
				}
				mp, _ := pm.GetPlugin(name)
				dir := filepath.Join(root, "installed", name)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				component := "daemon"
				if kind == "unrelated-reload" {
					component = "unrelated-component"
				}
				manifest := plugin.Manifest{Name: name, Version: "1.0.0", Transport: "http", Endpoint: "https://no-request.invalid", Components: plugin.NewComponentMap(map[string]*plugin.Component{component: {Enabled: true}})}
				raw, err := yaml.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), raw, 0600); err != nil {
					t.Fatal(err)
				}
				mp.Discovered.Dir = dir
				mp.Discovered.Source = plugin.SourceUser
				if _, err := host.ReloadPlugin(name); err != nil {
					t.Fatal(err)
				}
			}
			err := b.Router.ValidateBindings("variant")
			if kind == "unrelated-reload" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			assertCharacterizationRestart(t, err, old.tag, old.tag)
			if kind == "remove-restore" && !strings.Contains(err.Error(), "new owner <none>") {
				t.Fatalf("removal was not latched: %v", err)
			}
		})
	}
}

type bindingBarrierTransport struct {
	plugin.Transport
	entered, release chan struct{}
}

func (p *bindingBarrierTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	if req.Method == daemon.MethodTaskGet {
		close(p.entered)
		<-p.release
	}
	return p.Transport.Send(ctx, req)
}

func TestDaemonBindingsConcurrentAdmission(t *testing.T) {
	root := characterizationAppIsolation(t)
	pm, router, old := bindingFixture(t, root, false)
	mp, _ := pm.GetPlugin(old.tag)
	barrier := &bindingBarrierTransport{Transport: old, entered: make(chan struct{}), release: make(chan struct{})}
	mp.Transport = barrier
	b := resolveBindingFixture(t, root, router)
	invoke := newDaemonInvoke(b.Router)
	done := make(chan error, 1)
	go func() {
		_, err := invoke(context.Background(), daemon.MethodTaskGet, json.RawMessage(`{}`))
		done <- err
	}()
	<-barrier.entered
	next := &characterizationAppTransport{tag: "owner-B"}
	characterizationInsertAppPlugin(pm, next.tag, plugin.SourceUser, next, "daemon")
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	close(barrier.release)
	if err := <-done; err != nil {
		t.Fatalf("admitted original transport failed: %v", err)
	}
	_, err := invoke(context.Background(), daemon.MethodHydrateTask, json.RawMessage(`{}`))
	assertCharacterizationRestart(t, err, old.tag, next.tag)
	if old.count(daemon.MethodTaskGet) != 1 || old.count(daemon.MethodHydrateTask) != 0 || next.count(daemon.MethodHydrateTask) != 0 {
		t.Fatal("call crossed owner boundary")
	}
}

var _ escalation.PendingCountProvider = (*bindingEscalationProbe)(nil)

// App boot adds one binding listener to the existing activation and catalog listeners.
func TestDaemonBindingsSingleScopePerAppBoot(t *testing.T) {
	root := characterizationAppIsolation(t)
	cfg := &config.ResolvedConfig{Config: &config.Config{PluginsDisabled: hermeticDiskPlugins}, Scope: config.ScopeUser}
	host, err := New(filepath.Join(root, ".weft", "sdlc.db"), root, cfg, nil, "", "", capability.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	listenerCount := func() int { return reflect.ValueOf(host.pluginManager).Elem().FieldByName("ownershipListeners").Len() }
	if got := listenerCount(); got != 3 {
		t.Fatalf("boot listeners=%d, want one binding, one activation and one catalog listener", got)
	}
	pinned := host.DaemonComponentRouter()
	for i := 0; i < 5; i++ {
		for _, input := range []*plugin.ComponentRouter{pinned, plugin.NewComponentRouter(host.pluginManager)} {
			again, err := ResolveDaemonRouting(input)
			if err != nil || again != pinned {
				t.Fatalf("scope not reused: %p != %p; %v", again, pinned, err)
			}
		}
	}
	bindings := resolveBindingFixture(t, root, pinned)
	invoke := newDaemonInvoke(pinned)
	if bindings.Router != pinned || listenerCount() != 3 {
		t.Fatal("consumer constructed another scope or listener")
	}
	owner := pinned.Binding("daemon").Owner
	mp, ok := host.pluginManager.GetPlugin(owner)
	if !ok {
		t.Fatal("missing boot owner")
	}
	component := mp.Discovered.Manifest.Components.Get("daemon")
	component.Capabilities = append(component.Capabilities, plugin.CapabilityDecl{Name: "daemon:test-binding-change", Trust: "local"})
	if _, err := host.pluginManager.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
		t.Fatal(err)
	}
	host.refreshPluginTools()
	first := pinned.ValidateBindings("first consumer")
	if _, ok := first.(*plugin.DaemonBindingsChangedError); !ok {
		t.Fatalf("missing latch: %v", first)
	}
	_, second := invoke(context.Background(), "costs_summary", nil)
	_, third := bindings.Deps.EscalationProvider.ListPendingEscalations(context.Background())
	if first != second || first != third {
		t.Fatalf("consumers have different latch errors: %p %p %p", first, second, third)
	}
	again, err := ResolveDaemonRouting(pinned)
	if again != pinned || err != first || listenerCount() != 3 {
		t.Fatal("latched scope was replaced or registered another listener")
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if got := listenerCount(); got != 2 {
		t.Fatalf("binding listener not released on close: %d", got)
	}
}
