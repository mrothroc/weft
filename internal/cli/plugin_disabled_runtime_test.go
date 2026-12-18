package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	workercred "wefthq.dev/weft/internal/worker"
)

const disabledRemoteName = "fixture-remote-worker"

// runWaitReadyTrace names a ready file this harness publishes after runWait
// installs its signal handler. It is read only here, never by production code.
const runWaitReadyTrace = "WEFT_TEST_RUN_WAIT_READY"

// TestDisabledPluginCLIChild executes the real CLI bootstrap/app/dispatch in a
// fresh process so no command flags or global registries leak between calls.
func TestDisabledPluginCLIChild(t *testing.T) {
	marker := -1
	for i, arg := range os.Args {
		if arg == "--disabled-policy-cli" {
			marker = i
			break
		}
	}
	if marker < 0 {
		return
	}
	os.Args = append([]string{"weft"}, os.Args[marker+1:]...)
	if os.Getenv(coreHelpResolverTrace) != "" {
		resolve := resolveCoreHelpDeclarations
		resolveCoreHelpDeclarations = func() ([]app.ActiveBundleTool, error) {
			fmt.Fprintln(os.Stderr, "core help declarations resolved")
			return resolve()
		}
	}
	if path := os.Getenv(runWaitReadyTrace); path != "" {
		runWaitSignalReady = func() {
			if err := os.WriteFile(path, []byte("ready"), 0600); err != nil { // #nosec G703 -- The path is the launching test's own temporary directory.
				fmt.Fprintln(os.Stderr, "run wait ready:", err)
			}
		}
	}
	rootCmd.PersistentPostRunE = func(cmd *cobra.Command, args []string) error {
		if cliApp != nil {
			pm := cliApp.PluginManager()
			owner, ok := pm.PreferredPluginForComponent("daemon")
			if !ok {
				return fmt.Errorf("app has no daemon owner")
			}
			data, err := json.Marshal(map[string]string{"name": owner.Discovered.Manifest.Name, "source": owner.Discovered.Source})
			if err != nil {
				return err
			}
			if err = os.WriteFile(filepath.Join(projectRoot(), "app-provider.json"), data, 0600); err != nil {
				return err
			}
		}
		return closeApp(cmd, args)
	}
	Execute()
	os.Exit(0)
}

func buildDisabledRemote(t *testing.T) string {
	t.Helper()
	return cliartifact.SharedArtifact(t, "./internal/cli/testdata/disabled_remote_plugin", []string{"build"}, nil, nil)
}

func disabledTestProject(t *testing.T, binary, body string) string {
	t.Helper()
	for _, key := range []string{"WEFT_DB", "WEFT_PROJECT_ROOT", "WEFT_WORKSPACE", "WEFT_WORKER_CREDENTIAL", "WEFT_API_URL", "WEFT_WORKER_API_URL", "WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID", "WEFT_AUTH_TOKEN_PATH"} {
		t.Setenv(key, "")
	}
	home := t.TempDir()
	// The CLI resolves the physical project root, so the in-process worker
	// must use the same canonical root.
	root := canonicalTempDir(t)
	markProjectFixture(t, root)
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS", "1")
	disabledWriteConfig(t, root, body)
	dir := filepath.Join(home, ".weft", "plugins", disabledRemoteName)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("name: %s\nversion: 1.0.0\ntransport: stdio\nbinary: %s\nconsumes_credentials: true\ncomponents:\n  daemon:\n    enabled: true\n    capabilities:\n      - name: execution:process-drain-recovery-v1\n        category: execution\n        trust: cloud\n      - name: daemon:worker-operator\n        category: worker\n        trust: cloud\n", disabledRemoteName, binary)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	// Dispatch only leases; this executor is never invoked.
	if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte("executors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// App initialisation still resolves the declared engine on PATH and fails
	// closed without it, so the fixture supplies its own codex rather than
	// depending on one being installed on the host. It refuses to run, because
	// nothing here may invoke it.
	engines := t.TempDir()
	if err := os.WriteFile(filepath.Join(engines, "codex"), []byte("#!/bin/sh\necho 'fixture codex must not be invoked' >&2\nexit 97\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", engines+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(root)
	oldReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = oldReg })
	return root
}

func disabledWriteConfig(t *testing.T, root, body string) {
	t.Helper()
	// #nosec G703 -- callers supply only this test's temporary project or temporary HOME.
	if err := os.MkdirAll(config.ConfigDir(root), 0700); err != nil {
		t.Fatal(err)
	}
	// #nosec G703 -- this helper writes test config only inside the isolated test roots.
	if err := os.WriteFile(config.FilePath(root), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func disabledCLI(t *testing.T, root string, args ...string) map[string]any {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	argv := append([]string{"-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli"}, args...)
	cmd := exec.CommandContext(ctx, binary, argv...)
	cmd.Dir = root
	cmd.Env = runtimeenv.WorkerEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("CLI %v: %v\nstdout=%s\nstderr=%s", args, err, stdout.String(), stderr.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("CLI JSON: %v: %s", err, stdout.String())
	}
	return result
}

func disabledResultID(t *testing.T, result map[string]any) string {
	t.Helper()
	if id, ok := result["id"].(string); ok && id != "" {
		return id
	}
	for _, key := range []string{"project", "task", "data"} {
		if inner, ok := result[key].(map[string]any); ok {
			return disabledResultID(t, inner)
		}
	}
	t.Fatalf("response missing id: %v", result)
	return ""
}

type disabledCredentialSource struct{ credential workercred.Credential }

func (s *disabledCredentialSource) Load() (workercred.Credential, error) { return s.credential, nil }
func (s *disabledCredentialSource) Save(c workercred.Credential) error   { s.credential = c; return nil }
func (s *disabledCredentialSource) Delete() error                        { return nil }

func disabledCredentialSpy(t *testing.T) *int {
	t.Helper()
	calls := new(int)
	old := workerSelectCredentialBeforeSpawn
	workerSelectCredentialBeforeSpawn = func(string) (workerCredentialSelection, *pendingRootScopedCredentialDerivation, error) {
		*calls++
		cred := workercred.Credential{WorkerID: "fixture-worker", AccessToken: "synthetic-not-a-token", AccessTokenExpiry: time.Now().Add(time.Hour), RefreshToken: "synthetic-refresh", Attributes: map[string]string{"scope_id": "fixture-scope"}}
		return workerCredentialSelection{credential: cred, source: &disabledCredentialSource{credential: cred}, sourceLabel: "test-memory"}, nil, nil
	}
	t.Cleanup(func() { workerSelectCredentialBeforeSpawn = old })
	return calls
}

func TestDisabledPluginWorkerDispatchLease(t *testing.T) {
	nativeProcessRecoveryFixtureHost(t)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	binary := buildDisabledRemote(t)
	for _, disabled := range []bool{true, false} {
		name := "enabled_control"
		body := `{}`
		if disabled {
			name = "disabled"
			body = `{"plugins_disabled":["fixture-remote-worker"]}`
		}
		t.Run(name, func(t *testing.T) {
			root := disabledTestProject(t, binary, body)
			calls := disabledCredentialSpy(t)
			taskID := "remote-fixture-task"
			if disabled {
				projectID := disabledResultID(t, disabledCLI(t, root, "projects", "create", "--name", "disabled policy"))
				if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(processfixture.SingleStageProcessYAML), 0600); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(filepath.Join(root, "app-provider.json"))
				if err != nil {
					t.Fatal(err)
				}
				var observed map[string]string
				if err = json.Unmarshal(raw, &observed); err != nil {
					t.Fatal(err)
				}
				if observed["source"] != plugin.SourceBundled {
					t.Fatalf("app daemon source=%q, want bundled: %s", observed["source"], raw)
				}
				taskID = disabledResultID(t, disabledCLI(t, root, "tasks", "create", "--project-id", projectID, "--name", "dispatch lease proof", "--description", "fixture task"))
				disabledCLI(t, root, "tasks", "dispatch", taskID, "--executor", "codex")
			}
			var logs bytes.Buffer
			oldLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(oldLogger) })
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			reg, pm, selected, err := loadWorkerPlugins(ctx, root, "")
			if pm != nil {
				t.Cleanup(func() { _ = pm.Close() })
			}
			if err != nil {
				t.Fatal(err)
			}
			owner, ok := pm.PreferredPluginForComponent("daemon")
			if !ok {
				t.Fatal("no active daemon provider")
			}
			if disabled && owner.Discovered.Source != plugin.SourceBundled {
				t.Errorf("disabled worker daemon provider=%s source=%s, want bundled", owner.Discovered.Manifest.Name, owner.Discovered.Source)
			}
			if !disabled && owner.Discovered.Manifest.Name != disabledRemoteName {
				t.Errorf("enabled daemon provider=%s, want remote fixture", owner.Discovered.Manifest.Name)
			}
			identity := coreworker.WorkerIdentity{WorkerID: "fixture-worker", Engines: []string{"codex"}, MaxParallel: 1, Version: "1.0", Labels: map[string]string{coreworker.ProjectRootLabel: root}}
			leaser, _, lifecycle, _, err := buildWorkerBackend(ctx, &daemon.Config{}, root, "", reg.Has("daemon:worker-operator"), identity, pm, reg, selected, false)
			if err != nil {
				t.Fatal(err)
			}
			if disabled {
				if _, ok := leaser.(*pluginWorkerBackend); !ok {
					t.Errorf("disabled backend=%T, want plain plugin backend", leaser)
				}
			} else {
				if _, ok := leaser.(*pluginWorkerCredentialBackend); !ok {
					t.Errorf("control backend=%T, want credential backend", leaser)
				}
			}
			registered, err := lifecycle.Register(ctx, identity)
			if err != nil || !registered.Accepted {
				t.Fatalf("register: %+v %v", registered, err)
			}
			t.Cleanup(func() { _ = lifecycle.Close() })
			lease, err := leaser.LeaseTask(ctx)
			if err != nil {
				t.Fatalf("lease CLI-dispatched task: %v; worker root %q; pending queue project roots %v", err, root, disabledPendingQueueRoots(t, root))
			}
			if lease == nil || lease.TaskID != taskID || lease.LeaseToken == "" {
				t.Errorf("lease=%+v, want task %s and token", lease, taskID)
			}
			_ = lifecycle.Close()
			_ = pm.Close()
			starts, readErr := os.ReadFile(filepath.Join(root, "remote-starts"))
			if disabled {
				if *calls != 0 {
					t.Errorf("disabled credential selection calls=%d, want 0", *calls)
				}
				if selected.credential.WorkerID != "" {
					t.Errorf("disabled selected credential=%q", selected.credential.WorkerID)
				}
				if !os.IsNotExist(readErr) {
					t.Errorf("disabled plugin spawned: marker=%q error=%v", starts, readErr)
				}
				if reg.Has("daemon:worker-operator") {
					t.Error("disabled remote capability registered")
				}
				found := false
				for _, line := range strings.Split(logs.String(), "\n") {
					var row map[string]any
					if json.Unmarshal([]byte(line), &row) == nil && row["plugin"] == disabledRemoteName && row["reason"] == "plugins_disabled" && row["source"] == plugin.SourceUser && row["project_root"] == root {
						found = true
					}
				}
				if !found {
					t.Error("missing structured disabled-plugin skip record")
				}
			} else {
				if *calls != 1 {
					t.Errorf("control credential selection calls=%d, want 1", *calls)
				}
				if readErr != nil || len(bytes.TrimSpace(starts)) == 0 {
					t.Errorf("control process marker missing: %v", readErr)
				}
			}
		})
	}
}

func TestDisabledPluginScheduler(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	binary := buildDisabledRemote(t)
	for _, disabled := range []bool{true, false} {
		name := "enabled_control"
		body := `{}`
		if disabled {
			name = "disabled"
			body = `{"plugins_disabled":["fixture-remote-worker"]}`
		}
		t.Run(name, func(t *testing.T) {
			root := disabledTestProject(t, binary, body)
			pm, router, err := loadDaemonSchedulerPlugins(root, captureFixtureInputs().Inputs)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pm.Close() })
			if !router.HasDaemonProvider() {
				t.Fatal("scheduler has no active provider")
			}
			owner, _ := pm.PreferredPluginForComponent("daemon")
			if disabled && owner.Discovered.Source != plugin.SourceBundled {
				t.Errorf("disabled scheduler provider=%s, want bundled", owner.Discovered.Manifest.Name)
			}
			if !disabled && owner.Discovered.Manifest.Name != disabledRemoteName {
				t.Errorf("control scheduler provider=%s", owner.Discovered.Manifest.Name)
			}
			assertDisabledRoute(t, router, disabled)
			_ = pm.Close()
			data, err := os.ReadFile(filepath.Join(root, "remote-starts"))
			if disabled && !os.IsNotExist(err) {
				t.Errorf("disabled scheduler spawned remote plugin: %q %v", data, err)
			}
			if !disabled && (err != nil || len(data) == 0) {
				t.Errorf("control marker missing: %v", err)
			}
		})
	}
}

func TestDisabledPluginRuntimeConfigError(t *testing.T) {
	binary := buildDisabledRemote(t)
	for _, tier := range []string{"project", "user"} {
		for _, loader := range []string{"worker", "scheduler", "oneshot", "workspace"} {
			t.Run(tier+"/"+loader, func(t *testing.T) {
				root := disabledTestProject(t, binary, `{}`)
				bad := root
				if tier == "user" {
					bad = os.Getenv("HOME")
				}
				disabledWriteConfig(t, bad, `{broken`)
				calls := disabledCredentialSpy(t)
				var err error
				bindProcessProject(t)
				switch loader {
				case "worker":
					_, pm, _, e := loadWorkerPlugins(context.Background(), root, "")
					err = e
					if pm != nil {
						_ = pm.Close()
					}
				case "scheduler":
					pm, _, e := loadDaemonSchedulerPlugins(root, captureFixtureInputs().Inputs)
					err = e
					if pm != nil {
						_ = pm.Close()
					}
				case "oneshot":
					_, closeFn, e := newOneShotDaemonRouterImpl(root, "test", "test")
					err = e
					if closeFn != nil {
						closeFn()
					}
				case "workspace":
					_, closeFn, e := newWorkspaceAdapter(true)
					err = e
					if closeFn != nil {
						closeFn()
					}
				}
				if err == nil {
					t.Error("malformed config must refuse runtime loading")
				}
				if *calls != 0 {
					t.Errorf("malformed config selected credentials %d times", *calls)
				}
				if data, e := os.ReadFile(filepath.Join(root, "remote-starts")); !os.IsNotExist(e) {
					t.Errorf("malformed config spawned plugin: %q %v", data, e)
				}
			})
		}
	}
}

// The one-shot and workspace paths bypass the app and worker loaders entirely.
func TestDisabledPluginOtherLoaders(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	binary := buildDisabledRemote(t)
	for _, loader := range []string{"oneshot", "workspace"} {
		for _, disabled := range []bool{true, false} {
			name, body := "enabled_control", `{}`
			if disabled {
				name, body = "disabled", `{"plugins_disabled":["fixture-remote-worker"]}`
			}
			t.Run(loader+"/"+name, func(t *testing.T) {
				root := disabledTestProject(t, binary, body)
				if loader == "workspace" {
					path := filepath.Join(os.Getenv("HOME"), ".weft", "plugins", disabledRemoteName, "plugin.yaml")
					// #nosec G703 -- HOME was set to t.TempDir by disabledTestProject in this subtest.
					f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					_, err = f.WriteString("  storage:\n    enabled: true\n")
					closeErr := f.Close()
					if err != nil || closeErr != nil {
						t.Fatalf("storage manifest: %v %v", err, closeErr)
					}
					resolved, err := config.Resolve(root)
					if err != nil {
						t.Fatal(err)
					}
					pm := plugin.NewPluginManager()
					t.Cleanup(func() { _ = pm.Close() })
					if err := resolveWorkspacePlugins(pm, root, "", resolved.Config, true); err != nil {
						t.Fatal(err)
					}
					owner, ok := pm.PreferredPluginForComponent("storage")
					if !ok {
						t.Fatal("workspace has no storage owner")
					}
					if disabled && owner.Discovered.Source != plugin.SourceBundled {
						t.Errorf("disabled workspace provider=%s", owner.Discovered.Manifest.Name)
					}
					if !disabled && owner.Discovered.Manifest.Name != disabledRemoteName {
						t.Errorf("control workspace provider=%s", owner.Discovered.Manifest.Name)
					}
					_ = pm.Close()
				} else {
					router, cleanup, err := newOneShotDaemonRouterImpl(root, "test", "test")
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(cleanup)
					assertDisabledRoute(t, router, disabled)
					cleanup()
				}
				assertDisabledMarker(t, root, disabled)
			})
		}
	}
}

func assertDisabledMarker(t *testing.T, root string, disabled bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "remote-starts"))
	if disabled && !os.IsNotExist(err) {
		t.Errorf("disabled plugin spawned: %q %v", data, err)
	}
	if !disabled && (err != nil || len(data) == 0) {
		t.Errorf("control startup marker missing: %q %v", data, err)
	}
}

func assertDisabledRoute(t *testing.T, router *plugin.ComponentRouter, disabled bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, lifecycle := newPluginWorkerBackend(router)
	registered, err := lifecycle.Register(ctx, coreworker.WorkerIdentity{WorkerID: "route-fixture", Engines: []string{"codex"}, MaxParallel: 1})
	if err != nil {
		t.Fatalf("daemon register route: %v", err)
	}
	if err := lifecycle.Close(); err != nil {
		t.Fatal(err)
	}
	if !registered.Accepted {
		t.Fatalf("daemon registration refused: %+v", registered)
	}
	if !disabled && registered.WorkerID != "fixture-worker" {
		t.Errorf("control request did not reach fixture: %+v", registered)
	}
}

func TestDisabledPluginListOptOut(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	binary := buildDisabledRemote(t)
	root := disabledTestProject(t, binary, `{"plugins_disabled":["fixture-remote-worker"]}`)
	for _, format := range []string{"json", "text"} {
		cmd := pluginListV2Cmd()
		if err := cmd.Flags().Set("output", format); err != nil {
			t.Fatal(err)
		}
		// Verbose makes disabled status visible in the table too.
		cmd.Flags().Bool("verbose", true, "test")
		var runErr error
		bindProcessProject(t)
		out := captureStdout(t, func() { runErr = cmd.RunE(cmd, nil) })
		if runErr != nil {
			t.Fatal(runErr)
		}
		if format == "json" {
			var rows []pluginInfo
			if err := json.Unmarshal([]byte(out), &rows); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, row := range rows {
				if row.Name == disabledRemoteName {
					found = true
					if row.Status != "disabled" || row.Source != plugin.SourceUser {
						t.Errorf("disabled row=%+v", row)
					}
				}
			}
			if !found {
				t.Error("explicit plugin list inventory omitted disabled fixture row")
			}
		} else if !strings.Contains(out, disabledRemoteName) || !strings.Contains(out, "disabled") {
			t.Errorf("table omitted disabled fixture: %s", out)
		}
	}
	report := inspectPluginBuilds(root, disabledRemoteName)
	if len(report.Plugins) != 1 || report.Plugins[0].Reason != "disabled_plugin" {
		t.Errorf("plugin check disabled disposition: %+v", report)
	}
	assertDisabledMarker(t, root, true)
}

func TestDisabledPluginStaticConfigError(t *testing.T) {
	// No plugin is ever executed by these static entrypoints.
	binary := buildDisabledRemote(t)
	for _, command := range []string{"docs_list", "docs_get", "workflow_show", "workflow_reset", "init", "plugin_list", "plugin_check", "app"} {
		t.Run(command, func(t *testing.T) {
			root := disabledTestProject(t, binary, `{broken`)
			var err error
			bindProcessProject(t)
			switch command {
			case "docs_list":
				err = docsListCmd.RunE(docsListCmd, nil)
			case "docs_get":
				err = docsGetCmd.RunE(docsGetCmd, []string{"agent-onboarding"})
			case "workflow_show":
				err = runWorkflowShow(workflowShowCmd, nil)
			case "workflow_reset":
				err = runWorkflowReset(workflowResetCmd, nil)
			case "init":
				// A new project inherits malformed user config; init must not extract a workflow.
				if e := os.RemoveAll(filepath.Join(root, ".weft")); e != nil {
					t.Fatal(e)
				}
				disabledWriteConfig(t, os.Getenv("HOME"), `{broken`)
				err = runInit(initCmd, nil)
				if _, e := os.Stat(filepath.Join(root, ".weft", "workflows", "default.yaml")); !os.IsNotExist(e) {
					t.Errorf("init extracted workflow despite unreadable policy: %v", e)
				}
			case "plugin_list":
				cmd := pluginListV2Cmd()
				bindProcessProject(t)
				err = cmd.RunE(cmd, nil)
			case "plugin_check":
				report := inspectPluginBuilds(root, "")
				if report.ExitCode != 2 || !strings.HasPrefix(report.Reason, "config_unreadable:") {
					t.Fatalf("plugin check falsely verified policy: %+v", report)
				}
				err = fmt.Errorf("expected refusal")
			case "app":
				exe, e := os.Executable()
				if e != nil {
					t.Fatal(e)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli", "projects", "create", "--name", "must refuse")
				cmd.Dir = root
				cmd.Env = runtimeenv.WorkerEnv(os.Environ())
				out, e := cmd.CombinedOutput()
				err = e
				if e != nil && !strings.Contains(string(out), "config") {
					t.Fatalf("app refused for unrelated reason: %s", out)
				}
			}
			if err == nil {
				t.Errorf("%s must refuse unreadable disabled-plugin policy", command)
			}
			assertDisabledMarker(t, root, true)
		})
	}
}

// disabledPendingQueueRoots reports the project roots of pending queue rows, so
// a lease miss names any root mismatch between dispatch and the worker.
func disabledPendingQueueRoots(t *testing.T, root string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, ".weft", "sdlc.db")+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		return []string{"unreadable: " + err.Error()}
	}
	defer func() { _ = db.Close() }() // Best-effort diagnostic read.
	rows, err := db.Query(`SELECT project_root FROM task_queue WHERE status = 'pending'`)
	if err != nil {
		return []string{"unreadable: " + err.Error()}
	}
	defer func() { _ = rows.Close() }() // Best-effort diagnostic read.
	var roots []string
	for rows.Next() {
		var value string
		if rows.Scan(&value) == nil {
			roots = append(roots, value)
		}
	}
	return roots
}
