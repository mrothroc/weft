package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"gopkg.in/yaml.v3"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestDaemonCallerBindingsRefresh(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	for _, kind := range []string{"owner-change", "no-op", "unrelated"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "WEFT_HOME", t.TempDir()).Inputs
			pm, _, old := characterizationCLIPlugin(t, root, "cloud", inputs)
			router := workerDaemonRouter(pm)
			scheduler := newPluginSchedulerBackend(router)
			scheduler.setFrontier([]string{"owner-a-frontier"})
			lease := leaseDaemonCallerScheduler(t, scheduler, old)
			_, source, _ := newPluginWorkerBackend(router)
			backend := source.(*pluginWorkerBackend)
			watch, err := newTaskWatchDaemonInvokeFor(fakeTaskWatchHost{router: router})
			if err != nil {
				t.Fatal(err)
			}
			var next *fakeDaemonTransport
			switch kind {
			case "owner-change":
				next = insertDaemonCallerNextOwner(pm)
			case "unrelated":
				pm.InsertTestPlugin("unrelated", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "unrelated", Components: plugin.NewComponentMap(map[string]*plugin.Component{"unrelated": {Enabled: true}})}}, Transport: &fakeDaemonTransport{responses: map[string]json.RawMessage{}}, State: plugin.StateActive, ActiveComps: map[string]bool{"unrelated": true}})
			}
			if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
				t.Fatal(err)
			}
			before := len(old.captured)
			calls := []func() error{
				func() error { return backend.AckTask(context.Background(), "lease") },
				func() error { return scheduler.Ack(context.Background(), lease.LeaseToken) },
				func() error {
					_, err := watch(context.Background(), mcp.DaemonMethodStatus(), json.RawMessage(`{}`))
					return err
				},
			}
			for _, call := range calls {
				err := call()
				if kind == "owner-change" {
					if err == nil {
						t.Fatal("retained caller did not refuse")
					}
					for _, part := range []string{"surface", "daemon-owner", "next-owner", "restart the daemon"} {
						if !strings.Contains(err.Error(), part) {
							t.Fatalf("refusal=%v lacks %s", err, part)
						}
					}
				} else if err != nil {
					t.Fatalf("negative latch: %v", err)
				}
			}
			if kind == "owner-change" {
				if len(old.captured) != before || len(next.captured) != 0 || len(scheduler.CurrentScope()) != 0 {
					t.Fatal("retained caller used stale owner/scope")
				}
			} else {
				if len(old.captured) != before+len(calls) {
					t.Fatal("negative latch failed to route all retained callers")
				}
				if len(scheduler.CurrentScope()) != 1 {
					t.Fatal("negative latch dropped scope")
				}
			}
		})
	}
}

func TestAuthLoginNamesDisabledURLProvider(t *testing.T) {
	root := characterizationCLIIsolation(t)
	markProjectFixture(t, root)
	for _, key := range []string{"WEFT_API_URL", "WEFT_WORKER_API_URL", "WEB_APP_URL", "WEFT_AUTH_TOKEN_PATH"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(root, ".weft", "plugins", "disabled-auth")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{Name: "disabled-auth", Version: "1.0.0", Transport: "http", Endpoint: "https://no-network.invalid", Components: plugin.NewComponentMap(map[string]*plugin.Component{"auth": {Enabled: true, Config: map[string]any{"api_url": "https://no-network.invalid/api"}}})}
	raw, err := yaml.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{"plugins_disabled":["disabled-auth"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	factory := authSourceFactory
	authSourceFactory = func(context.Context) (authSource, error) {
		t.Fatal("disabled auth login tried to boot/keychain/network")
		return nil, nil
	}
	t.Cleanup(func() { authSourceFactory = factory })
	bindProcessProject(t)
	err = authLoginCmd.RunE(authLoginCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "disabled-auth") || !strings.Contains(err.Error(), "plugins_disabled") {
		t.Fatalf("login diagnostic=%v", err)
	}
}
