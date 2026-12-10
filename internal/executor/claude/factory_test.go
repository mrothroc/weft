package claude

import (
	"os"
	"path/filepath"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// The WorkerArgs tests below moved from internal/cli (buildClaudeArgs) when
// the worker claude recipe was unified into this package.

func TestWorkerArgs_WithMCPConfig(t *testing.T) {
	tmpDir := t.TempDir()

	mcpPath := filepath.Join(tmpDir, ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatalf("writing .mcp.json: %v", err)
	}

	args := WorkerArgs(tmpDir, "")

	want := []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--mcp-config", mcpPath, "--permission-mode", "bypassPermissions"}
	if len(args) != len(want) {
		t.Fatalf("expected %d args, got %d: %v", len(want), len(args), args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], want[i])
		}
	}
}

func TestWorkerArgs_WithoutMCPConfig(t *testing.T) {
	args := WorkerArgs(t.TempDir(), "")
	want := []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages"}
	assertArgs(t, args, want)
}

func TestWorkerArgs_EmptyProjectRoot(t *testing.T) {
	args := WorkerArgs("", "")
	want := []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages"}
	assertArgs(t, args, want)
}

func TestWorkerArgs_ModelFlows(t *testing.T) {
	tmpDir := t.TempDir()
	mcpPath := filepath.Join(tmpDir, ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatalf("writing .mcp.json: %v", err)
	}

	args := WorkerArgs(tmpDir, "claude-opus-5")

	want := []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--model", "claude-opus-5", "--mcp-config", mcpPath, "--permission-mode", "bypassPermissions"}
	if len(args) != len(want) {
		t.Fatalf("expected %d args, got %d: %v", len(want), len(args), args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], want[i])
		}
	}
}

// TestNewWorkerAdapterFactory verifies the worker recipe: streaming
// cliexec.CLIExecutor, stdin task spec, verbosity routing, no timeout, and
// the per-lease model override flowing into --model (previously dropped by
// the internal/cli construction).
func TestNewWorkerAdapterFactory(t *testing.T) {
	factory := NewWorkerAdapterFactory("", coreexecutor.VerbosityVerbose)
	got, err := factory(executor.ExecutorConfig{Name: "claude", Adapter: "claude", Model: "claude-opus-5"})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	cli, ok := got.(*cliexec.CLIExecutor)
	if !ok {
		t.Fatalf("executor type = %T, want *cliexec.CLIExecutor", got)
	}
	if cli.Binary != "claude" {
		t.Errorf("Binary = %q, want claude", cli.Binary)
	}
	if !cli.Stdin {
		t.Error("Stdin = false, want true (task spec via stdin)")
	}
	if cli.Timeout != 0 {
		t.Errorf("Timeout = %v, want 0 (leased tasks are not wall-clock bounded)", cli.Timeout)
	}
	if cli.Verbosity != coreexecutor.VerbosityVerbose {
		t.Errorf("Verbosity = %v, want VerbosityVerbose", cli.Verbosity)
	}
	wantArgs := []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--model", "claude-opus-5"}
	if len(cli.Args) != len(wantArgs) {
		t.Fatalf("Args = %v, want %v", cli.Args, wantArgs)
	}
	for i := range wantArgs {
		if cli.Args[i] != wantArgs[i] {
			t.Errorf("Args[%d] = %q, want %q", i, cli.Args[i], wantArgs[i])
		}
	}
	if cli.StdoutTransform == nil {
		t.Fatal("StdoutTransform = nil, want Claude stream-json text transform")
	}
}

// TestNewAdapterFactory verifies the in-process recipe constructs a
// ClaudeCodeExecutor and applies the config model override.
func TestNewAdapterFactory(t *testing.T) {
	factory := NewAdapterFactory(nil)
	got, err := factory(executor.ExecutorConfig{Name: "claude", Adapter: "claude", Model: "claude-opus-5"})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	exec, ok := got.(*ClaudeCodeExecutor)
	if !ok {
		t.Fatalf("executor type = %T, want *ClaudeCodeExecutor", got)
	}
	if exec.config.Model != "claude-opus-5" {
		t.Errorf("Model = %q, want claude-opus-5", exec.config.Model)
	}
	if exec.config.BinaryPath != "claude" {
		t.Errorf("BinaryPath = %q, want claude", exec.config.BinaryPath)
	}
}

func assertArgs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("expected %d args, got %d: %v", len(want), len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("args[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
