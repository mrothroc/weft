//go:build darwin || linux

package mcp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/core/testutil/gitfixture"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/nativecapture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const settingsWorkflow = `process: {name: opaque}
initial: alpha
states:
 - {name: alpha, executor_action: compose, execution: {session_affinity: alpha}}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
`

func settingsWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func settingsConfig(effort string) string {
	return "executors:\n - name: native\n   adapter: codex\n   model: configured-model\n   max_concurrent: 1\n   options: {effort: " + effort + "}\n"
}

func settingsMCPFixture(t *testing.T) (string, string, *iexecutor.ExecutorRegistry, app.DaemonBindings) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ingressGit(t, root, "init", "-q", "-b", "main")
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	settingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), settingsWorkflow)
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/daemon.db*\n.weft/run-sessions/\n.weft/daemon.yaml\n")
	ingressGit(t, root, "add", ".")
	ingressGit(t, root, "-c", "commit.gpgsign=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	settingsWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), settingsConfig("low"))
	// The in-process codex executor carries the readiness probe, so the recorder
	// answers `codex login status` without counting it as an engine turn.
	binary, capture := nativecapture.NewNativeCaptureWithReadiness(t, nativecapture.CaptureTempDir+`printf '%s\n' '{"type":"thread.started","thread_id":"fixture-session"}' '{"type":"turn.completed"}'
`, "login", "status")

	registry := iexecutor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{Surface: builtins.SurfaceInProcess, ProjectRoot: root, LookPath: func(string) (string, error) { return binary, nil }})
	cfg, err := daemon.LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	ex := cfg.Executors[0]
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: ex.Name, Adapter: ex.Adapter, Model: ex.Model, Options: ex.Options, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	bindings, err := app.ResolveDaemonBindings(root, registry, mcp.DispatchDeps{}, nil, nil, nil, nil, nil, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	return root, capture, registry, bindings
}

func TestMCPAppDaemonOptionsReachAdhocAdapter(t *testing.T) {
	root, capture, registry, bindings := settingsMCPFixture(t)
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	source := bindings.Deps.DispatchConfigSource
	reads := 0
	bindings.Deps.DispatchConfigSource = func() (mcp.DispatchConfigSnapshot, error) {
		reads++
		snapshot, err := source()
		if err == nil {
			settingsWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), settingsConfig("high"))
		}
		return snapshot, err
	}
	tool := mcp.NewDaemonToolWithDeps(registry, bindings.Deps)
	var want []string
	mcpOverride := expectedInProcessDocsMCPOverride(t)
	for turn, effort := range []string{"low", "high"} {
		result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": "opaque fixture", "executor": "native", "root": root})
		if result.IsError {
			t.Fatalf("configured ad hoc dispatch: %s", daemonResultText(t, result))
		}
		if reads != turn+1 {
			t.Fatalf("config reads=%d; want %d", reads, turn+1)
		}
		args := nativecapture.AllNativeArgs(t, capture)
		caches := nativecapture.ManagedCodexCaches(t, capture, turn+1, layout.Root)
		grantSnapshot := gitfixture.ReadManagedSnapshot(t, root, nativecapture.CaptureFile(capture, turn+1, "git"))
		grantRoots, grantErr := json.Marshal(append(grantSnapshot.LeaseWriteDirectories(), caches.GoBuild, caches.Lint))
		if grantErr != nil {
			t.Fatal(grantErr)
		}
		grant := "sandbox_workspace_write.writable_roots=" + string(grantRoots)
		workspace := grantSnapshot.Workspace
		want = append(want, "exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "configured-model", "-C", workspace, "-c", `model_reasoning_effort="`+effort+`"`, "-c", grant)
		want = append(want, mcpOverride...)
		want = append(want, caches.OverrideArgs()...)
		want = append(want, "--json", "-")
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("frozen in-process argv=%q want=%q", args, want)
		}
	}
}

func TestMCPExecutionSettingsPreserveRestartLatch(t *testing.T) {
	root, capture, registry, bindings := settingsMCPFixture(t)
	latch := &plugin.DaemonBindingsChangedError{Surface: "dispatch", OldOwner: "owner-a", NewOwner: "owner-b", Reason: "fixture owner changed"}
	reads := 0
	bindings.Deps.ValidateBindings = func(string) error { return latch }
	bindings.Deps.DispatchConfigSource = func() (mcp.DispatchConfigSnapshot, error) { reads++; return mcp.DispatchConfigSnapshot{}, nil }
	tool := mcp.NewDaemonToolWithDeps(registry, bindings.Deps)
	for _, placement := range []string{"adhoc", "pool"} {
		result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "placement": placement, "prompt": "opaque fixture", "executor": "native", "root": root})
		if !result.IsError || !strings.Contains(daemonResultText(t, result), latch.Error()) {
			t.Fatalf("restart latch masked: %s", daemonResultText(t, result))
		}
	}
	if reads != 0 {
		t.Fatalf("read config past restart latch: %d", reads)
	}
	if data, err := os.ReadFile(filepath.Join(capture, "count")); !os.IsNotExist(err) {
		t.Fatalf("engine invoked past latch: %q %v", data, err)
	}
	// Typed foreground consumers retain the original latch as well.
	_, err := tool.ForegroundDispatchService(nil).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native", Root: root}})
	if !plugin.IsDaemonRestartRequired(err) {
		t.Fatalf("typed restart latch masked: %v", err)
	}
}

func expectedInProcessDocsMCPOverride(t *testing.T) []string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	return executortest.CodexDocsOnlyMCPOverride(t, binary, nil)
}
