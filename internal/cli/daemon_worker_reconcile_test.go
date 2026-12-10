package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"wefthq.dev/weft/internal/config"

	"wefthq.dev/weft/internal/plugin"
)

func TestLoadWorkerPluginsReconcilesOwners(t *testing.T) {
	for _, daemon := range []bool{false, true} {
		t.Run(map[bool]string{false: "no_daemon", true: "daemon"}[daemon], func(t *testing.T) {
			t.Setenv("WEFT_WORKER_CREDENTIAL", "")
			old := workerPluginDiscoverEnabled
			defer func() { workerPluginDiscoverEnabled = old }()
			workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
				components := map[string]*plugin.Component{"review": {Enabled: true, HandlesGateTypes: []string{"fixture_check"}}}
				if daemon {
					components["daemon"] = &plugin.Component{Enabled: true}
				}
				return []plugin.DiscoveredPlugin{{Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "fixture", Version: "1.0.0", Transport: "http", Endpoint: "http://127.0.0.1:1", Components: plugin.NewComponentMap(components)}}}, nil
			}
			_, pm, _, err := loadWorkerPlugins(context.Background(), t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pm.Close() }()
			if got := plugin.NewComponentRouter(pm).HasReviewProvider(); got != daemon {
				t.Fatalf("review active=%v want %v", got, daemon)
			}
			owner, ok := pm.OwnerForComponent("daemon")
			if daemon && (!ok || owner != "fixture") {
				t.Fatalf("daemon owner=%q found=%v", owner, ok)
			}
			if owner, ok := pm.OwnerForComponent("review"); daemon && (!ok || owner != "fixture") {
				t.Fatalf("review owner=%q found=%v", owner, ok)
			}
		})
	}
}

// TestLoadWorkerPlugins_RetainedComponentSet mirrors app boot's retention pin:
// losing daemon ownership must not remove the bundled plugin's gates component.
func TestLoadWorkerPlugins_RetainedComponentSet(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	old := workerPluginDiscoverEnabled
	t.Cleanup(func() { workerPluginDiscoverEnabled = old })
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{
			{
				Source: plugin.SourceBundled,
				Manifest: &plugin.Manifest{
					Name: "bundled-fixture", Version: "1.0.0",
					Transport: "http", Endpoint: "http://127.0.0.1:1",
					Components: plugin.NewComponentMap(map[string]*plugin.Component{
						"daemon": {Enabled: true},
						"gates":  {Enabled: true},
					}),
				},
			},
			{
				Source: plugin.SourceUser,
				Manifest: &plugin.Manifest{
					Name: "installed-fixture", Version: "1.0.0",
					Transport: "http", Endpoint: "http://127.0.0.1:1",
					Components: plugin.NewComponentMap(map[string]*plugin.Component{
						"daemon": {Enabled: true},
						"review": {Enabled: true, HandlesGateTypes: []string{"fixture_check"}},
					}),
				},
			},
		}, nil
	}
	_, pm, _, err := loadWorkerPlugins(context.Background(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pm.Close() })
	for component, want := range map[string]string{
		"daemon": "installed-fixture",
		"gates":  "bundled-fixture",
		"review": "installed-fixture",
	} {
		if owner, ok := pm.OwnerForComponent(component); !ok || owner != want {
			t.Errorf("%s owner=%q found=%v, want %q", component, owner, ok, want)
		}
	}
	if !plugin.NewComponentRouter(pm).HasReviewProvider() {
		t.Error("reconciled review owner is not active")
	}
}

func TestDaemonBoot_ReviewOwnerDeclaresNoGateTypes(t *testing.T) {
	for _, scheduler := range []bool{false, true} {
		for _, typed := range []bool{false, true} {
			t.Run(fmt.Sprintf("scheduler=%v/typed=%v", scheduler, typed), func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
				t.Setenv("WEFT_WORKER_CREDENTIAL", "")
				oldWorker, oldScheduler := workerPluginDiscoverEnabled, daemonSchedulerDiscoverEnabled
				t.Cleanup(func() { workerPluginDiscoverEnabled, daemonSchedulerDiscoverEnabled = oldWorker, oldScheduler })
				discover := func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
					c := &plugin.Component{Enabled: true}
					if typed {
						c.HandlesGateTypes = []string{"fixture_check"}
					}
					return []plugin.DiscoveredPlugin{{Source: plugin.SourceProject, Manifest: &plugin.Manifest{
						Name: "aaa-review-empty", Version: "1.0.0", Transport: "http", Endpoint: "http://127.0.0.1:1",
						Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}, "review": c}),
					}}}, nil
				}
				workerPluginDiscoverEnabled, daemonSchedulerDiscoverEnabled = discover, discover
				var pm *plugin.PluginManager
				var err error
				if scheduler {
					pm, _, err = loadDaemonSchedulerPlugins(t.TempDir(), captureFixtureInputs().Inputs)
				} else {
					_, pm, _, err = loadWorkerPlugins(context.Background(), t.TempDir(), "")
				}
				if pm != nil {
					t.Cleanup(func() { _ = pm.Close() })
				}
				if typed {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil {
					t.Fatal("boot succeeded with an owner that advertises nothing")
				}
				var diagnostic *plugin.ReviewOwnerDeclaresNoGateTypesError
				if !errors.As(err, &diagnostic) || diagnostic.Plugin != "aaa-review-empty" {
					t.Fatalf("missing typed owner diagnostic: %v", err)
				}
			})
		}
	}
}
