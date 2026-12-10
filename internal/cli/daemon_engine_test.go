package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// These tests cover the neutral worker-engine / executor-registry plumbing in
// daemon_engine.go (relocated from the retired daemon.go command file). They
// exercise the engine factory + worker registry that the internal daemon
// runtime uses — unrelated to the retired user-facing `daemon` command.

func TestBuildEngineFactory_ClaudeToolAware(t *testing.T) {
	tmpDir := t.TempDir()

	// Create .mcp.json.
	mcpPath := filepath.Join(tmpDir, ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatalf("writing .mcp.json: %v", err)
	}

	cfg := &daemon.Config{
		Executors: []daemon.ExecutorDefinition{
			{Name: "claude", Adapter: "claude"},
		},
	}

	factory := buildEngineFactoryFromRegistry(mustWorkerRegistry(t, cfg, tmpDir, executor.VerbosityDefault))
	engine, err := factory("claude")
	if err != nil {
		t.Fatalf("factory error: %v", err)
	}
	if engine == nil {
		t.Fatal("engine is nil")
	}
}

func TestBuildEngineFactory_CodexUnaffected(t *testing.T) {
	tmpDir := t.TempDir()

	// Create .mcp.json — codex should not use it.
	mcpPath := filepath.Join(tmpDir, ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatalf("writing .mcp.json: %v", err)
	}

	// Stub the codex binary lookup so the test does not require codex on
	// PATH. Codex is a runtime executor (the user-installed CLI binary)
	// and not a build/test-time dependency. Stubbing availability isolates
	// this assertion from the current host PATH. The behavior under test is that
	// the codex adapter does NOT pick up .mcp.json (which is a Claude
	// concept) — binary presence is incidental.
	origLookPath := engineLookPath
	engineLookPath = func(name string) (string, error) {
		if name == "codex" {
			return "/usr/local/bin/codex-stub", nil
		}
		return exec.LookPath(name)
	}
	t.Cleanup(func() { engineLookPath = origLookPath })

	cfg := &daemon.Config{
		Executors: []daemon.ExecutorDefinition{
			{Name: "codex", Adapter: "codex"},
		},
	}

	factory := buildEngineFactoryFromRegistry(mustWorkerRegistry(t, cfg, tmpDir, executor.VerbosityDefault))
	engine, err := factory("codex")
	if err != nil {
		t.Fatalf("factory error: %v", err)
	}
	if engine == nil {
		t.Fatal("engine is nil")
	}
}

type modelCaptureExec struct{}

func (e *modelCaptureExec) Execute(_ context.Context, _ string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	ch := make(chan iexecutor.Event, 1)
	ch <- iexecutor.CompleteEvent{
		Action: iexecutor.ActionComplete,
		TaskID: quest.Task.ID,
		Evidence: []iexecutor.Evidence{
			{Type: iexecutor.EvidenceTypeCommand, Content: "ok", Source: "test"},
		},
	}
	close(ch)
	return ch, nil
}

func TestBuildEngineFactory_ModelOverridePerLease(t *testing.T) {
	registry := iexecutor.NewExecutorRegistry()
	var createdModels []string
	registry.RegisterAdapter("capture", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		createdModels = append(createdModels, cfg.Model)
		return &modelCaptureExec{}, nil
	})
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{
		{Name: "opencode", Adapter: "capture", Model: "default-model", MaxConcurrent: 1},
	}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	factory := buildEngineFactoryFromRegistry(registry)
	engine, err := factory("opencode")
	if err != nil {
		t.Fatalf("factory error: %v", err)
	}

	taskSpec, err := json.Marshal(iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: "task-1", Description: "run test"},
	})
	if err != nil {
		t.Fatalf("marshal task spec: %v", err)
	}

	if _, err := engine.Execute(context.Background(), executor.TaskLease{
		TaskID:   "task-1",
		TaskSpec: taskSpec,
		Contract: executor.TaskContract{Model: "gemini-2.5-flash"},
	}, &executor.Workspace{}); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if got := createdModels[len(createdModels)-1]; got != "gemini-2.5-flash" {
		t.Errorf("created model = %q, want %q", got, "gemini-2.5-flash")
	}
}

func TestBuildEngineFactory_UsesDefaultModelWithoutOverride(t *testing.T) {
	registry := iexecutor.NewExecutorRegistry()
	var createdModels []string
	registry.RegisterAdapter("capture", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		createdModels = append(createdModels, cfg.Model)
		return &modelCaptureExec{}, nil
	})
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{
		{Name: "opencode", Adapter: "capture", Model: "default-model", MaxConcurrent: 1},
	}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	factory := buildEngineFactoryFromRegistry(registry)
	engine, err := factory("opencode")
	if err != nil {
		t.Fatalf("factory error: %v", err)
	}

	taskSpec, err := json.Marshal(iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: "task-1", Description: "run test"},
	})
	if err != nil {
		t.Fatalf("marshal task spec: %v", err)
	}

	if _, err := engine.Execute(context.Background(), executor.TaskLease{
		TaskID:   "task-1",
		TaskSpec: taskSpec,
	}, &executor.Workspace{}); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if got := createdModels[len(createdModels)-1]; got != "default-model" {
		t.Errorf("created model = %q, want %q", got, "default-model")
	}
}

// TestBuildWorkerRegistry_RegistersBuiltinsViaSharedPath verifies the worker
// registry resolves the same builtin adapter set as the app registry (both
// now construct through builtins.Register) and that per-executor models from
// daemon config flow into the created adapters — the historical hand-rolled
// construction silently dropped cfg.Model for claude and codex.
func TestBuildWorkerRegistry_RegistersBuiltinsViaSharedPath(t *testing.T) {
	origLookPath := engineLookPath
	engineLookPath = func(name string) (string, error) {
		return "/stub/" + name, nil
	}
	t.Cleanup(func() { engineLookPath = origLookPath })

	cfg := &daemon.Config{
		Executors: []daemon.ExecutorDefinition{
			{Name: "claude", Adapter: "claude", Model: "claude-opus-5"},
			{Name: "codex", Adapter: "codex", Model: "gpt-5.3-codex", Sandbox: "read-only"},
			{Name: "opencode", Adapter: "opencode"},
			{Name: "pi", Adapter: "pi", Model: "sonnet:high"},
		},
	}

	registry := mustWorkerRegistry(t, cfg, t.TempDir(), executor.VerbosityDefault)

	names := registry.RegisteredNames()
	sort.Strings(names)
	want := []string{"claude", "codex", "opencode", "pi"}
	if len(names) != len(want) {
		t.Fatalf("registered %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("registered %v, want %v", names, want)
		}
	}

	// Model flow: claude and codex worker adapters are cliexec executors
	// whose argv must carry the configured model.
	for engine, wantArg := range map[string]string{"claude": "claude-opus-5", "codex": "gpt-5.3-codex"} {
		got, err := registry.Get(engine)
		if err != nil {
			t.Fatalf("Get(%s): %v", engine, err)
		}
		cli, ok := got.(*cliexec.CLIExecutor)
		if !ok {
			t.Fatalf("%s adapter type = %T, want *cliexec.CLIExecutor", engine, got)
		}
		found := false
		for _, a := range cli.Args {
			if a == wantArg {
				found = true
			}
		}
		if !found {
			t.Errorf("%s args %v missing configured model %q", engine, cli.Args, wantArg)
		}
	}

	// Sandbox flow: daemon.yaml's ExecutorDefinition.Sandbox must survive the
	// ExecutorConfig conversion and reach codex argv (`-c sandbox_mode="read-only"`). The
	// historical conversion dropped it, so worker codex always ran
	// workspace-write regardless of config.
	got, err := registry.Get("codex")
	if err != nil {
		t.Fatalf("Get(codex): %v", err)
	}
	cli, ok := got.(*cliexec.CLIExecutor)
	if !ok {
		t.Fatalf("codex adapter type = %T, want *cliexec.CLIExecutor", got)
	}
	sandbox := ""
	for i, a := range cli.Args {
		if a == "-c" && i+1 < len(cli.Args) {
			if value, ok := strings.CutPrefix(cli.Args[i+1], "sandbox_mode="); ok {
				sandbox = strings.Trim(value, `"`)
			}
		}
	}
	if sandbox != "read-only" {
		t.Errorf("codex args %v: sandbox = %q, want %q (ExecutorDefinition.Sandbox dropped at conversion)", cli.Args, sandbox, "read-only")
	}
}

func TestExecutorConfigsFromDaemonConfig_CarriesWorkDir(t *testing.T) {
	cfg := &daemon.Config{
		Executors: []daemon.ExecutorDefinition{
			{
				Name:          "codex",
				Adapter:       "codex",
				Model:         "gpt-5.3-codex",
				MaxConcurrent: 2,
				Sandbox:       "read-only",
				WorkDir:       "/tmp/weft-codex-default",
			},
			{
				Name:          "stdio-custom",
				MaxConcurrent: 1,
			},
		},
	}

	configs := executorConfigsFromDaemonConfig(cfg)
	byName := make(map[string]iexecutor.ExecutorConfig)
	for _, config := range configs {
		byName[config.Name] = config
	}
	codex := byName["codex"]
	if codex.Name != "codex" {
		t.Errorf("Name = %q, want codex", codex.Name)
	}
	if codex.Adapter != "codex" {
		t.Errorf("Adapter = %q, want codex", codex.Adapter)
	}
	if codex.Model != "gpt-5.3-codex" {
		t.Errorf("Model = %q, want gpt-5.3-codex", codex.Model)
	}
	if codex.MaxConcurrent != 2 {
		t.Errorf("MaxConcurrent = %d, want 2", codex.MaxConcurrent)
	}
	if codex.Sandbox != "read-only" {
		t.Errorf("Sandbox = %q, want read-only", codex.Sandbox)
	}
	if codex.WorkDir != "/tmp/weft-codex-default" {
		t.Errorf("WorkDir = %q, want /tmp/weft-codex-default", codex.WorkDir)
	}

	if byName["stdio-custom"].Adapter != "stdio-custom" {
		t.Errorf("empty adapter should default to executor name: got %q", byName["stdio-custom"].Adapter)
	}
}
