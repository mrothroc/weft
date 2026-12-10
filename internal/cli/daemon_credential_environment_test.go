package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

// Report presence and exact equality, never write credential values to disk.
func daemonFixtureCredentialEnvironment() map[string]bool {
	observed := make(map[string]bool)
	for _, key := range plugin.CredentialEnvKeys() {
		value, present := os.LookupEnv(key)
		observed[key] = present
		observed[key+".matches"] = present && value == key+"-canary"
	}
	observed[workercred.EnvCredentialVariable] = os.Getenv(workercred.EnvCredentialVariable) != ""
	return observed
}

func setupDaemonCredentialFixture(t *testing.T, consumes bool, mode string) string {
	t.Helper()
	home, root := setupOneShotDaemonProject(t)
	setExecutionCredentialRuntime(t)
	t.Setenv("WEFT_PLUGIN_ENV_MODE", mode)
	for _, key := range plugin.CredentialEnvKeys() {
		t.Setenv(key, key+"-canary")
	}
	installOneShotOwnerFixture(t, home, root)
	path := filepath.Join(home, ".weft", "plugins", oneShotOwnerFixture, "plugin.yaml")
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	mustAuthWrite(t, path, string(data)+fmt.Sprintf("consumes_credentials: %t\n", consumes))
	return root
}

func assertDaemonCredentialEnvironment(t *testing.T, pm *plugin.PluginManager, want, worker bool) {
	t.Helper()
	mp, found := pm.GetPlugin(oneShotOwnerFixture)
	if !found {
		t.Fatal("fixture not loaded")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	response, err := mp.Transport.Send(ctx, &plugin.Request{Type: plugin.TypeRequest, RequestID: "env-observation", Component: "daemon", Method: "fixture.credentials"})
	if err != nil {
		t.Fatal(err)
	}
	var observed map[string]bool
	if err := json.Unmarshal(response.Result, &observed); err != nil {
		t.Fatal(err)
	}
	for _, key := range plugin.CredentialEnvKeys() {
		if observed[key] != want || observed[key+".matches"] != want {
			t.Errorf("child credential %s present=%v matches=%v; want %v", key, observed[key], observed[key+".matches"], want)
		}
	}
	if observed[workercred.EnvCredentialVariable] != worker {
		t.Error("worker-specific credential presence changed")
	}
}

func TestDaemonLoaderCredentialEnvironment(t *testing.T) {
	for _, route := range []string{"scheduler", "oneshot"} {
		for _, mode := range []string{"enforce", "observe"} {
			for _, consumes := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/consumer=%t", route, mode, consumes), func(t *testing.T) {
					root := setupDaemonCredentialFixture(t, consumes, mode)
					var pm *plugin.PluginManager
					if route == "scheduler" {
						var err error
						pm, _, err = loadDaemonSchedulerPlugins(root, captureFixtureInputs().Inputs)
						if pm != nil {
							t.Cleanup(func() { _ = pm.Close() })
						}
						if err != nil {
							t.Fatal(err)
						}
					} else {
						router, cleanup, err := newOneShotDaemonRouterImpl(root, "credential regression", "fixture.credentials")
						if cleanup != nil {
							t.Cleanup(cleanup)
						}
						if err != nil {
							t.Fatal(err)
						}
						pm = router.Manager()
					}
					// The one-shot router uses plugin.AttachPluginEnvironment, like main app boot,
					// to forward operator credentials to declared consumers in both modes.
					// loadDaemonSchedulerPlugins adds no credential overlay. Its consumers inherit
					// ambient credentials only in observe mode. Both routes strip them for non-consumers.
					assertDaemonCredentialEnvironment(t, pm, consumes && (route == "oneshot" || mode == "observe"), false)
				})
			}
		}
	}
}

func TestDaemonManagerCredentialOverlay(t *testing.T) {
	for _, mode := range []string{"enforce", "observe"} {
		for _, consumes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/consumer=%t", mode, consumes), func(t *testing.T) {
				root := setupDaemonCredentialFixture(t, consumes, mode)
				discovered, err := plugin.DiscoverEnabled(root, nil)
				if err != nil {
					t.Fatal(err)
				}
				for i := range discovered {
					discovered[i].Env = map[string]string{"WEFT_PROJECT_ROOT": root}
					for _, key := range plugin.CredentialEnvKeys() {
						discovered[i].Env[key] = os.Getenv(key)
					}
				}
				pm := plugin.NewPluginManager()
				t.Cleanup(func() { _ = pm.Close() })
				if err := pm.Load(discovered); err != nil {
					t.Fatal(err)
				}
				if err := pm.Activate(oneShotOwnerFixture, []string{"daemon"}); err != nil {
					t.Fatal(err)
				}
				assertDaemonCredentialEnvironment(t, pm, consumes, false)
			})
		}
	}
}

func TestDaemonManagerWorkerCredentialOverride(t *testing.T) {
	for _, mode := range []string{"enforce", "observe"} {
		for _, consumes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/consumer=%t", mode, consumes), func(t *testing.T) {
				root := setupDaemonCredentialFixture(t, consumes, mode)
				discovered, err := plugin.DiscoverEnabled(root, nil)
				if err != nil {
					t.Fatal(err)
				}
				for i := range discovered {
					discovered[i].Env = map[string]string{"WEFT_PROJECT_ROOT": root}
				}
				pm := plugin.NewPluginManager()
				t.Cleanup(func() { _ = pm.Close() })
				if err := pm.Load(discovered); err != nil {
					t.Fatal(err)
				}
				mp, found := pm.GetPlugin(oneShotOwnerFixture)
				if !found {
					t.Fatal("fixture not loaded")
				}
				if err := applyRemoteWorkerCredentialEnv(mp, root, "", oneShotFixtureCredential("worker")); err != nil {
					t.Fatal(err)
				}
				if err := pm.Activate(oneShotOwnerFixture, []string{"daemon"}); err != nil {
					t.Fatal(err)
				}
				assertDaemonCredentialEnvironment(t, pm, false, true)
			})
		}
	}
}
