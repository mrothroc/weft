package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

func TestDaemonWorkspaceEnvChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "workspace-env-child" {
		return
	}
	value, present := os.LookupEnv("WEFT_WORKSPACE")
	data, _ := json.Marshal(map[string]any{"value": value, "present": present, "pid": os.Getpid()})
	if err := os.WriteFile(os.Args[len(os.Args)-1], data, 0600); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		os.Exit(2)
	}
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(3)
	}
	if err := writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "workspace-fixture", Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion, Components: []string{"daemon", "storage"}}); err != nil {
		os.Exit(4)
	}
	for {
		b, err := reader.ReadFrame()
		if err != nil {
			break
		}
		var req plugin.Request
		if json.Unmarshal(b, &req) != nil {
			os.Exit(5)
		}
		if req.Type == "shutdown" {
			break
		}
		if err := writer.WriteFrame(plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(`{}`)}); err != nil {
			break
		}
	}
	os.Exit(0)
}

func TestDaemonWorkspaceEnvironmentPaths(t *testing.T) {
	for _, route := range []string{"scheduler", "worker", "oneshot", "workspace", "remote-credential"} {
		t.Run(route, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			t.Setenv("WEFT_WORKER_CREDENTIAL", "")
			t.Setenv("WEFT_WORKSPACE", "evil")
			root, cwd := t.TempDir(), t.TempDir()
			t.Chdir(cwd)
			if err := saveBindings(&workspaceBindings{Bindings: []workspaceBinding{{Name: "root-name", Path: root}, {Name: "cwd-name", Path: cwd}}}); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "env.json")
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, ".weft", "plugins", "workspace-fixture")
			if err = os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(dir, "run")
			body := "#!/bin/sh\nexec " + strconv.Quote(binary) + " -test.run=^TestDaemonWorkspaceEnvChild$ -- workspace-env-child " + strconv.Quote(out) + "\n"
			if err = os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			manifest := "name: workspace-fixture\nversion: 1.0.0\ntransport: stdio\nbinary: " + script + "\ncomponents:\n  daemon:\n    enabled: true\n  storage:\n    enabled: true\n"
			if err = os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			dp := plugin.DiscoveredPlugin{Dir: dir, Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "workspace-fixture", Version: "1.0.0", Transport: "stdio", Binary: script, Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}, "storage": {Enabled: true}})}}
			oldS, oldW, oldB := daemonSchedulerDiscoverEnabled, workerPluginDiscoverEnabled, workspaceDiscover
			t.Cleanup(func() {
				daemonSchedulerDiscoverEnabled, workerPluginDiscoverEnabled, workspaceDiscover = oldS, oldW, oldB
			})
			discover := func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
				return []plugin.DiscoveredPlugin{dp}, nil
			}
			daemonSchedulerDiscoverEnabled, workerPluginDiscoverEnabled, workspaceDiscover = discover, discover, discover
			var pm *plugin.PluginManager
			want := "root-name"
			switch route {
			case "scheduler":
				pm, _, err = loadDaemonSchedulerPlugins(root, captureFixtureInputs().Inputs)
			case "worker":
				_, pm, _, err = loadWorkerPlugins(context.Background(), root, "")
			case "oneshot":
				var cleanup func()
				_, cleanup, err = newOneShotDaemonRouterImpl(root, "test", "test")
				if cleanup != nil {
					defer cleanup()
				}
				want = "cwd-name"
			case "workspace":
				pm = plugin.NewPluginManager()
				err = resolveWorkspacePlugins(pm, root, "", &config.Config{}, true)
				want = "cwd-name"
			case "remote-credential":
				// Test the late credential overlay on an already attached environment.
				dp.Env = map[string]string{"WEFT_WORKSPACE": "root-name"}
				pm = plugin.NewPluginManager()
				err = pm.Load([]plugin.DiscoveredPlugin{dp})
				if err == nil {
					mp, _ := pm.GetPlugin("workspace-fixture")
					err = applyRemoteWorkerCredentialEnv(mp, root, "", workercred.Credential{})
					if err == nil {
						err = pm.Activate("workspace-fixture", []string{"daemon"})
					}
				}
			}
			if pm != nil {
				defer func() { _ = pm.Close() }()
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			var observed struct {
				Value   string `json:"value"`
				Present bool   `json:"present"`
			}
			if err = json.Unmarshal(data, &observed); err != nil {
				t.Fatal(err)
			}
			if !observed.Present || observed.Value != want {
				t.Fatalf("%s child workspace=%+v want %q", route, observed, want)
			}
		})
	}
}

func TestDaemonWorkspaceBindingErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	initializeStoreLoaderRoot(t, root)
	t.Chdir(root)
	path, err := bindingsFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"scheduler", "worker", "oneshot", "workspace"} {
		t.Run(route, func(t *testing.T) {
			var pm *plugin.PluginManager
			var err error
			switch route {
			case "scheduler":
				pm, _, err = loadDaemonSchedulerPlugins(root, captureFixtureInputs().Inputs)
			case "worker":
				_, pm, _, err = loadWorkerPlugins(context.Background(), root, "")
			case "oneshot":
				var cleanup func()
				_, cleanup, err = newOneShotDaemonRouterImpl(root, "test", "test")
				if cleanup != nil {
					defer cleanup()
				}
			case "workspace":
				pm = plugin.NewPluginManager()
				err = resolveWorkspacePlugins(pm, root, "", &config.Config{}, true)
			}
			if pm != nil {
				_ = pm.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "bindings") {
				t.Fatalf("expected binding attach error, got %v", err)
			}
		})
	}
}
