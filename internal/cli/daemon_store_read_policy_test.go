package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestDaemonStoreReadPolicy(t *testing.T) {
	cache := cliartifact.WarmStorageCache(t)
	for _, mode := range []string{"enforce", "observe"} {
		for _, loader := range []string{"scheduler", "worker"} {
			for _, arm := range []string{"canonical", "typo", "existing-alternate", "missing-marker", "nonregular-marker", "missing-root", "flag-canonical", "env-over-flag"} {
				t.Run(mode+"/"+loader+"/"+arm, func(t *testing.T) {
					// Discovery, configuration, credentials and bundle materialization stay in temporary roots.
					for _, entry := range os.Environ() {
						key, _, _ := strings.Cut(entry, "=")
						if strings.HasPrefix(key, "WEFT_") {
							t.Setenv(key, "")
						}
					}
					t.Setenv("WEFT_PLUGIN_ENV_MODE", mode)
					t.Setenv("HOME", t.TempDir())
					t.Setenv("WEFT_HOME", t.TempDir())
					t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", cache)
					runtime := t.TempDir()
					if err := os.Chmod(runtime, 0700); err != nil {
						t.Fatal(err)
					}
					t.Setenv("WEFT_RUNTIME_DIR", runtime)
					t.Setenv(plugin.StoreAbsentReadsEnvKey, "1")
					root := t.TempDir()
					t.Chdir(t.TempDir())
					dir := filepath.Join(root, ".weft")
					if err := os.Mkdir(dir, 0700); err != nil {
						t.Fatal(err)
					}
					marker := filepath.Join(dir, "config.json")
					if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
					canonical := storepaths.ForProjectStore("", root).ProjectDB()
					selected := canonical
					previous := rootCmd
					rootCmd = &cobra.Command{Use: "weft"}
					rootCmd.PersistentFlags().String("db", "", "")
					t.Cleanup(func() { rootCmd = previous })
					suppliedRoot := root
					if arm == "nonregular-marker" {
						discovered, err := plugin.DiscoverEnabled(root, nil)
						if err != nil {
							t.Fatal(err)
						}
						oldS, oldW := daemonSchedulerDiscoverEnabled, workerPluginDiscoverEnabled
						t.Cleanup(func() { daemonSchedulerDiscoverEnabled, workerPluginDiscoverEnabled = oldS, oldW })
						discover := func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) { return discovered, nil }
						daemonSchedulerDiscoverEnabled, workerPluginDiscoverEnabled = discover, discover
					}
					switch arm {
					case "typo":
						selected += "b"
						t.Setenv("WEFT_DB", selected)
					case "existing-alternate":
						selected = filepath.Join(t.TempDir(), "alternate.db")
						t.Setenv("WEFT_DB", selected)
					case "missing-marker":
						if err := os.Remove(marker); err != nil {
							t.Fatal(err)
						}
					case "nonregular-marker":
						if err := os.Remove(marker); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(marker, 0700); err != nil {
							t.Fatal(err)
						}
					case "missing-root":
						suppliedRoot = ""
						t.Setenv("WEFT_DB", selected)
					case "flag-canonical":
						if err := rootCmd.PersistentFlags().Set("db", canonical); err != nil {
							t.Fatal(err)
						}
					case "env-over-flag":
						if err := rootCmd.PersistentFlags().Set("db", canonical+"b"); err != nil {
							t.Fatal(err)
						}
						t.Setenv("WEFT_DB", canonical)
					}
					// Seed the alternate file through the real plugin, with no host absence grant.
					if arm == "existing-alternate" {
						discovered, err := plugin.DiscoverEnabled(root, nil)
						if err != nil {
							t.Fatal(err)
						}
						pm := plugin.NewPluginManager()
						t.Cleanup(func() {
							if err := pm.Close(); err != nil {
								t.Errorf("close plugins: %v", err)
							}
						})
						for i := range discovered {
							discovered[i].Env = map[string]string{"WEFT_PROJECT_ROOT": root, "WEFT_DB": selected, plugin.StoreAbsentReadsEnvKey: "0"}
						}
						if err := pm.Load(discovered); err != nil {
							t.Fatal(err)
						}
						if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
							t.Fatal(err)
						}
						_, err = storageclient.New(plugin.NewComponentRouter(pm)).Send(context.Background(), "create", map[string]any{"entity": "projects", "body": map[string]string{"name": "alternate-proof"}})
						if err != nil {
							t.Fatal(err)
						}
						if err := pm.Close(); err != nil {
							t.Fatal(err)
						}
					}
					var pm *plugin.PluginManager
					var err error
					if loader == "scheduler" {
						pm, _, err = loadDaemonSchedulerPlugins(suppliedRoot, captureFixtureInputs().Inputs)
					} else {
						_, pm, _, err = loadWorkerPlugins(context.Background(), suppliedRoot, "")
					}
					if pm != nil {
						t.Cleanup(func() {
							if err := pm.Close(); err != nil {
								t.Errorf("close plugins: %v", err)
							}
						})
					}
					assertAbsent := func() {
						t.Helper()
						for _, path := range []string{selected, selected + "-wal", selected + "-shm"} {
							if _, err := os.Stat(path); !os.IsNotExist(err) {
								t.Fatalf("loader/read materialized store %s: %v", path, err)
							}
						}
					}
					refuse := arm == "typo" || arm == "missing-marker" || arm == "nonregular-marker" || arm == "missing-root"
					if err != nil {
						t.Fatalf("loader must boot despite absent selection: %v", err)
					}
					if arm != "existing-alternate" {
						assertAbsent()
					}
					bindings := pm.ComponentBindings("daemon")
					if len(bindings) == 0 {
						t.Fatal("no daemon owner")
					}
					owner, _ := pm.GetPlugin(bindings[0].Owner)
					client := storageclient.New(plugin.NewComponentRouter(pm))
					result, err := client.Send(context.Background(), "list", map[string]string{"entity": "projects"})
					if refuse {
						if err == nil || !strings.Contains(err.Error(), selected) || (suppliedRoot != "" && !strings.Contains(err.Error(), canonical)) {
							t.Fatalf("storage read did not refuse with selected/canonical message: %v", err)
						}
						if (arm == "missing-marker" || arm == "nonregular-marker") && !strings.Contains(err.Error(), "run weft init") {
							t.Fatalf("read lacks init remedy: %v", err)
						}
						assertAbsent()
						_, err = client.Send(context.Background(), "create", map[string]any{"entity": "projects", "body": map[string]string{"name": "after-loader-refusal"}})
						if err != nil {
							t.Fatalf("loader write failed: %v", err)
						}
						if _, err := os.Stat(selected); err != nil {
							t.Fatalf("loader write did not create: %v", err)
						}
						result, err = client.Send(context.Background(), "list", map[string]string{"entity": "projects"})
						if err != nil || !strings.Contains(string(result), "after-loader-refusal") {
							t.Fatalf("loader cached refusal: %v %s", err, result)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					var rows []map[string]json.RawMessage
					if err := client.DecodeList(result, &rows); err != nil {
						t.Fatal(err)
					}
					if arm == "existing-alternate" {
						if len(rows) != 1 || !strings.Contains(string(result), "alternate-proof") {
							t.Fatalf("alternate data not read: %s", result)
						}
					} else {
						if len(rows) != 0 {
							t.Fatalf("absent result=%s", result)
						}
						assertAbsent()
					}
					if owner.Discovered.Env["WEFT_DB"] != selected || (arm != "existing-alternate" && owner.Discovered.Env[plugin.StoreAbsentReadsEnvKey] != "1") {
						t.Fatalf("selected environment=%v", owner.Discovered.Env)
					}
				})
			}
		}
	}
}
