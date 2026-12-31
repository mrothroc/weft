//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/clifixture"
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
	clifixture.SettingsWrite(t, path, body)
}
func settingsConfig(effort string) string {
	return "executors:\n - name: native\n   adapter: codex\n   model: configured-model\n   max_concurrent: 1\n   options: {effort: " + effort + "}\n"
}

func settingsCLIFixture(t *testing.T) (string, string, app.DaemonBindings) {
	t.Helper()
	singleShotCommandFixture(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	settingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), settingsWorkflow)
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/daemon.db*\n.weft/run-sessions/\n.weft/daemon.yaml\n")
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	settingsWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), settingsConfig("low"))
	binary, capture := nativecapture.NewNativeCapture(t, `printf '%s\n' '{"type":"thread.started","thread_id":"fixture-session"}' '{"type":"turn.completed"}'
`)

	old := engineLookPath
	engineLookPath = func(string) (string, error) { return binary, nil }
	t.Cleanup(func() { engineLookPath = old })
	cfg, err := daemon.LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	configs := executorConfigsFromDaemonConfig(cfg)
	for _, config := range configs {
		if config.Name == "native" {
			config.Options["effort"] = "high"
		}
	}
	if cfg.Executors[0].Options["effort"] != "low" {
		t.Fatal("CLI conversion aliases config options")
	}
	registry := mustWorkerRegistry(t, cfg, root, executor.VerbosityQuiet)
	bindings, err := app.ResolveDaemonBindings(root, registry, mcp.DispatchDeps{}, nil, nil, nil, nil, nil, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	return root, capture, bindings
}

func TestCLIAppDaemonOptionsReachAdhocAdapter(t *testing.T) {
	root, capture, bindings := settingsCLIFixture(t)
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
	installCLIFixtureTool(t, bindings.Deps)
	var want []string
	mcpOverride := expectedCodexDocsMCPArgs(t)
	for turn, effort := range []string{"low", "high"} {
		tasksDispatchCmd.SetArgs([]string{"--prompt", "opaque fixture", "--placement", "adhoc", "--executor", "native", "--root", root})
		if err := tasksDispatchCmd.Execute(); err != nil {
			t.Fatalf("configured ad hoc dispatch: %v", err)
		}
		if reads != turn+1 {
			t.Fatalf("config reads=%d; want %d", reads, turn+1)
		}
		grantSnapshot := gitfixture.ReadPrivateManagedSnapshot(t, root, nativecapture.CaptureFile(capture, turn+1, "git"))
		grantRoots, grantErr := json.Marshal(grantSnapshot.LeaseWriteDirectories())
		if grantErr != nil {
			t.Fatal(grantErr)
		}
		grant := "sandbox_workspace_write.writable_roots=" + string(grantRoots)
		want = append(want, "exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "configured-model", "-c", `model_reasoning_effort="`+effort+`"`, "-c", grant)
		want = append(want, mcpOverride...)
		want = append(want, "--json", "-")
		got := nativecapture.AllNativeArgs(t, capture)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("frozen argv=%q want=%q", got, want)
		}
	}
}

func TestCLIExecutionSettingsPreserveRestartLatch(t *testing.T) {
	root, capture, bindings := settingsCLIFixture(t)
	latch := &plugin.DaemonBindingsChangedError{Surface: "dispatch", OldOwner: "owner-a", NewOwner: "owner-b", Reason: "fixture owner changed"}
	reads := 0
	bindings.Deps.ValidateBindings = func(string) error { return latch }
	bindings.Deps.DispatchConfigSource = func() (mcp.DispatchConfigSnapshot, error) { reads++; return mcp.DispatchConfigSnapshot{}, nil }
	installCLIFixtureTool(t, bindings.Deps)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "opaque fixture", "--placement", "adhoc", "--executor", "native", "--root", root})
	err := tasksDispatchCmd.Execute()
	var changed *plugin.DaemonBindingsChangedError
	if !errors.As(err, &changed) || changed != latch {
		t.Fatalf("restart latch masked: %v", err)
	}
	if reads != 0 {
		t.Fatalf("read config past restart latch: %d", reads)
	}
	if data, err := os.ReadFile(filepath.Join(capture, "count")); !os.IsNotExist(err) {
		t.Fatalf("engine invoked past latch: %q %v", data, err)
	}
}

func TestCLIExecutionSettingsLatchAfterPreparation(t *testing.T) {
	root, capture, bindings := settingsCLIFixture(t)
	var latch error
	bindings.Deps.ValidateBindings = func(string) error { return latch }
	tool := mcp.NewDaemonToolWithDeps(nil, bindings.Deps)
	service := tool.ForegroundDispatchService(nil)
	snapshot, err := service.SnapshotConfig()
	if err != nil {
		t.Fatal(err)
	}
	input := dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native", Root: root}}
	prepared, err := service.PrepareDispatch(t.Context(), input, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	latch = &plugin.DaemonBindingsChangedError{Surface: "dispatch", OldOwner: "owner-a", NewOwner: "owner-b", Reason: "fixture owner changed"}
	if _, err := service.PrepareDispatch(t.Context(), input, snapshot); !errors.Is(err, latch) {
		t.Fatalf("frozen preparation masked restart latch: %v", err)
	}
	if _, err := prepared.Submit(t.Context()); !errors.Is(err, latch) {
		t.Fatalf("prepared submission masked restart latch: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(capture, "count")); !os.IsNotExist(err) {
		t.Fatalf("engine invoked past latch: %q %v", data, err)
	}
}

// expectedCodexDocsMCPArgs mirrors the production managed-Codex MCP override:
// the running test binary stands in for the weft binary, and the server name is
// the same install constant the operator's Codex config uses.
func expectedCodexDocsMCPArgs(t *testing.T) []string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	command, err := json.Marshal(binary)
	if err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal([]string{"mcp", "--docs-only"})
	if err != nil {
		t.Fatal(err)
	}
	prefix := "mcp_servers." + install.ServerName
	return []string{"-c", prefix + ".command=" + string(command), "-c", prefix + ".args=" + string(args)}
}
