package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	workercred "wefthq.dev/weft/internal/worker"
)

// Run the real CLI in an isolated process so globals and os.Exit match a user
// invocation. The init-only route also pins the fallback PersistentPreRunE.
func TestStorageReadCLIChild(t *testing.T) {
	mode := os.Getenv("WEFT_STORAGE_TEST_CHILD")
	if mode == "" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"weft"}, os.Args[i+1:]...)
			break
		}
	}
	if mode == "execute" {
		Execute()
		os.Exit(0)
	}
	i := newInvocation()
	restore := i.bind(rootCmd)
	defer restore()
	if err := bootstrapEmbeddedProxyTools(os.Args[1:]); err != nil {
		panic(err)
	}
	if mode == "empty" {
		// Initialize a fully migrated store without inserting any domain rows.
		if err := registerStartupForTest(os.Args[1:], i.inputs); err != nil {
			panic(err)
		}
		client := storageclient.New(plugin.NewComponentRouter(cliApp.PluginManager()))
		var fixture struct{ ID string }
		ctx := context.Background()
		if err := client.SendAndDecode(ctx, "create", plugin.EntityRequest{Entity: "projects", Body: map[string]string{"name": "empty-store fixture"}}, &fixture); err != nil {
			panic(err)
		}
		if _, err := client.Send(ctx, "delete", plugin.EntityRequest{Entity: "projects", ID: fixture.ID}); err != nil {
			panic(err)
		}
		if err := closeApp(nil, nil); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	rootCmd.SetArgs(os.Args[1:])
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestIsStorageReadVerb(t *testing.T) {
	for _, verb := range []string{"list", "get", "search", "has", "get_by_task", "has-active", "list_items"} {
		if !isStorageReadVerb(verb) {
			t.Errorf("read %q: want true", verb)
		}
	}
	for _, verb := range []string{"create", "update", "delete", "claim", "complete", "batch_create", "begin", "end", "increment", "supersede", "unknown", "listen", "get_or_create", "get_or_create_item", "get-or-create-item"} {
		if isStorageReadVerb(verb) {
			t.Errorf("write/unknown %q: want false", verb)
		}
	}
}

func TestStartupHelpRequested(t *testing.T) {
	previousRoot := rootCmd
	rootCmd = &cobra.Command{Use: "weft"}
	t.Cleanup(func() { rootCmd = previousRoot })
	rootCmd.PersistentFlags().BoolP("verbose", "v", false, "verbose")
	tasks := &cobra.Command{Use: "tasks"}
	tasks.AddCommand(&cobra.Command{Use: "list", Run: func(*cobra.Command, []string) {}})
	projects := &cobra.Command{Use: "projects"}
	create := &cobra.Command{Use: "create", Run: func(*cobra.Command, []string) {}}
	create.Flags().String("name", "", "name")
	projects.AddCommand(create)
	rootCmd.AddCommand(tasks, projects)
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"tasks", "list", "--help"}, true},
		{[]string{"help", "tasks"}, true},
		{[]string{"tasks"}, true},
		{[]string{"projects", "create", "-h"}, true},
		{[]string{"tasks", "list", "-vh"}, true},
		{[]string{"--help", "tasks", "list"}, true},
		{[]string{"tasks", "list", "--help=false"}, false},
		{[]string{"tasks", "list", "--help", "--help=false"}, false},
		{[]string{"tasks", "list", "--", "--help"}, false},
		{[]string{"projects", "create", "--name", "--help"}, false},
		{[]string{"tasks", "list"}, false},
		// A word the static tree cannot resolve below a help-only parent can
		// name an action only the live catalog contributes (a project or
		// installed plugin under the host's `tasks`). Invoking it is not a help
		// request, so the live registration must run before Cobra parses it.
		{[]string{"tasks", "claim", "--task-id", "scope", "--agent-id", "subject"}, false},
		{[]string{"tasks", "claim"}, false},
		{[]string{"-v", "tasks", "claim", "--task-id", "scope"}, false},
		{[]string{"tasks", "claim", "--help"}, true},
		{[]string{"tasks", "claim", "--task-id", "scope", "-h"}, true},
		{[]string{"tasks", "--help"}, true},
		// `help` below a parent is Cobra's usage word, never an action.
		{[]string{"tasks", "help"}, true},
		{[]string{"tasks", "help", "claim"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			if got := startupHelpRequested(resolveInvocation(rootCmd, tc.args)); got != tc.want {
				t.Fatalf("startupHelpRequested = %t; want %t", got, tc.want)
			}
		})
	}
}

func TestInitAppHelpSkipsBoot(t *testing.T) {
	cmd := &cobra.Command{Use: "list", Run: func(*cobra.Command, []string) {}}
	cmd.InitDefaultHelpFlag()
	if err := cmd.ParseFlags([]string{"--help"}); err != nil {
		t.Fatal(err)
	}
	// No project exists here, so accidental boot fails before loading plugins.
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_URL", "")
	if err := initApp(cmd, nil, newInvocation().inputs); err != nil {
		t.Fatal(err)
	}
	if cliApp != nil {
		t.Fatal("help initialized the App")
	}
}

func TestDBPathFromArgsTerminator(t *testing.T) {
	t.Setenv("WEFT_DB", "")
	fallback := dbPath()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"tasks", "list", "--", "--db", "ignored.db"}, fallback},
		{[]string{"tasks", "list", "--", "--db=ignored.db"}, fallback},
		{[]string{"--db", "chosen.db", "tasks", "list", "--", "--db=ignored.db"}, "chosen.db"},
		{[]string{"--db", "--", "tasks", "list"}, "--"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			if got := dbPathFromArgs(tc.args); got != tc.want {
				t.Fatalf("dbPathFromArgs = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestExpectedStoreRefusalDiagnostics(t *testing.T) {
	var output bytes.Buffer
	inspected := false
	err := fmt.Errorf("startup: %w", &app.ExpectedStoreRefusal{Path: "missing.db", Canonical: "canonical.db"})
	emitPluginFailureDiagnosticsWith(&output, err, true, func(string) pluginCheckReport { inspected = true; return pluginCheckReport{} })
	if inspected || output.Len() != 0 {
		t.Fatalf("expected refusal produced diagnostics: %s", output.String())
	}
}

func TestStoreReadLaunchEnvChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "store-read-env-child" {
		return
	}
	value, present := os.LookupEnv(plugin.StoreAbsentReadsEnvKey)
	data, err := json.Marshal(map[string]any{"value": value, "present": present})
	if err != nil {
		os.Exit(6)
	}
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

func TestStoreReadLaunchEnvironment(t *testing.T) {
	for _, mode := range []string{"enforce", "observe"} {
		for _, route := range []string{"scheduler", "worker", "oneshot", "workspace", "remote-credential"} {
			t.Run(mode+"/"+route, func(t *testing.T) {
				t.Setenv("WEFT_PLUGIN_ENV_MODE", mode)
				runtimeDir := t.TempDir()
				if err := os.Chmod(runtimeDir, 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("WEFT_RUNTIME_DIR", runtimeDir)
				t.Setenv("HOME", t.TempDir())
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
				t.Setenv("WEFT_WORKER_CREDENTIAL", "")
				t.Setenv(plugin.StoreAbsentReadsEnvKey, "1")
				t.Setenv("WEFT_DB", filepath.Join(t.TempDir(), "typo.db"))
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
				body := "#!/bin/sh\nexec " + strconv.Quote(binary) + " -test.run=^TestStoreReadLaunchEnvChild$ -- store-read-env-child " + strconv.Quote(out) + "\n"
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
					defer func() {
						if err := pm.Close(); err != nil {
							t.Errorf("close plugins: %v", err)
						}
					}()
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
				if observed.Value != "" && observed.Value != "0" {
					t.Fatalf("%s child received unauthorized grant=%+v", route, observed)
				}
			})
		}
	}
}
