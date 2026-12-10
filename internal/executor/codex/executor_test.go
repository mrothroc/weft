package codex

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
)

func testQuest() *executor.Quest {
	return &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          "task-42",
			Title:       "Implement widget",
			Description: "Build the widget feature",
			Status:      "in_progress",
			Priority:    "high",
		},
	}
}

func collectEvents(t *testing.T, ch <-chan executor.Event) []executor.Event {
	t.Helper()
	var events []executor.Event
	for ev := range ch {
		events = append(events, ev)
	}
	return events
}

func TestCodexExecutor_MockScript(t *testing.T) {
	// Create a mock script that reads stdin and echoes it.
	dir := t.TempDir()
	script := filepath.Join(dir, "mock-codex")
	content := `#!/bin/sh
cat
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	complete, ok := events[0].(executor.CompleteEvent)
	if !ok {
		t.Fatalf("event type = %T, want CompleteEvent", events[0])
	}
	if complete.TaskID != "task-42" {
		t.Errorf("TaskID = %q, want %q", complete.TaskID, "task-42")
	}
	if len(complete.Evidence) == 0 {
		t.Fatal("expected evidence")
	}
	if !strings.Contains(complete.Evidence[0].Content, "Implement widget") {
		t.Errorf("evidence content = %q, want to contain task title", complete.Evidence[0].Content)
	}
	if complete.Evidence[0].Type != executor.EvidenceTypeOutput {
		t.Errorf("evidence type = %q, want %q", complete.Evidence[0].Type, executor.EvidenceTypeOutput)
	}
}

// TestCodexExecutorCLINotFound verifies clear error when codex binary is missing.
func TestCodexExecutorCLINotFound(t *testing.T) {
	// Inject a lookPath stub to simulate a missing binary.
	missing := func(file string) (string, error) {
		return "", fmt.Errorf("executable file not found in $PATH")
	}

	// Test via the adapter factory path — should fail at creation time.
	factory := NewAdapterFactory(missing)
	_, err := factory(executor.ExecutorConfig{
		Name:    "test-codex",
		Adapter: "codex",
		Model:   "codex-mini",
	})
	if err == nil {
		t.Fatal("expected error when codex binary is not on PATH")
	}
	if !strings.Contains(err.Error(), "codex CLI not found") {
		t.Errorf("error = %q, want to contain 'codex CLI not found'", err.Error())
	}

	// Also test that the direct executor path gives a clear failure.
	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: "/nonexistent/codex-binary-xyz",
		Timeout:    executortest.Timeout(),
	})
	ch, execErr := exec.Execute(context.Background(), "", testQuest())
	if execErr != nil {
		t.Fatalf("Execute should not return error directly: %v", execErr)
	}
	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}
	if !strings.Contains(failed.Reason, "CLI execution failed") {
		t.Errorf("reason = %q, want to contain 'CLI execution failed'", failed.Reason)
	}
}

func TestCodexExecutor_NonexistentBinary(t *testing.T) {
	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: "/nonexistent/codex-binary",
		Timeout:    executortest.Timeout(),
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute should not return error directly: %v", err)
	}

	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}
	if !strings.Contains(failed.Reason, "CLI execution failed") {
		t.Errorf("reason = %q, want to contain 'CLI execution failed'", failed.Reason)
	}
}

func TestCodexExecutor_ContextCancellation(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "slow-codex")
	content := `#!/bin/sh
exec sleep 30
`
	executortest.WriteFakeEngine(t, script, content)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    500 * time.Millisecond,
	})

	ch, err := exec.Execute(ctx, "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}
	// Context cancellation may surface as a CLI error or a killed process exit code.
	if !strings.Contains(failed.Reason, "CLI execution failed") && !strings.Contains(failed.Reason, "codex exited with code") {
		t.Errorf("reason = %q, want to contain failure info", failed.Reason)
	}
}

func TestCodexExecutor_FailedExitCode(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fail-codex")
	content := `#!/bin/sh
echo "some output"
echo "compilation failed" >&2
exit 1
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}
	if !strings.Contains(failed.Reason, "compilation failed") {
		t.Errorf("reason = %q, want to contain stderr message", failed.Reason)
	}
	if !strings.Contains(failed.Reason, "code 1") {
		t.Errorf("reason = %q, want to mention exit code", failed.Reason)
	}
	if len(failed.Evidence) == 0 {
		t.Fatal("expected evidence on failure")
	}
	if !strings.Contains(failed.Evidence[0].Content, "some output") {
		t.Errorf("evidence = %q, want stdout content", failed.Evidence[0].Content)
	}
}

// TestCodexExecutorEventParsing verifies that exit codes map to correct event types.
func TestCodexExecutorEventParsing(t *testing.T) {
	tests := []struct {
		name       string
		script     string
		wantType   string
		wantTaskID string
	}{
		{
			name:       "exit_0_produces_complete",
			script:     "#!/bin/sh\necho 'task done'\n",
			wantType:   "complete",
			wantTaskID: "task-42",
		},
		{
			name:       "exit_1_produces_failed",
			script:     "#!/bin/sh\necho 'error' >&2\nexit 1\n",
			wantType:   "failed",
			wantTaskID: "task-42",
		},
		{
			name:       "exit_2_produces_failed",
			script:     "#!/bin/sh\nexit 2\n",
			wantType:   "failed",
			wantTaskID: "task-42",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := filepath.Join(dir, "codex-"+tc.name)
			executortest.WriteFakeEngine(t, script, tc.script)

			exec := NewCodexExecutor(CodexConfig{
				BinaryPath: script,
				Timeout:    executortest.Timeout(),
			})

			ch, err := exec.Execute(context.Background(), "", testQuest())
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}

			events := collectEvents(t, ch)
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}

			got := events[0].Type()
			if got != tc.wantType {
				t.Errorf("event type = %q, want %q", got, tc.wantType)
			}

			switch ev := events[0].(type) {
			case executor.CompleteEvent:
				if ev.TaskID != tc.wantTaskID {
					t.Errorf("TaskID = %q, want %q", ev.TaskID, tc.wantTaskID)
				}
			case executor.FailedEvent:
				if ev.TaskID != tc.wantTaskID {
					t.Errorf("TaskID = %q, want %q", ev.TaskID, tc.wantTaskID)
				}
			}
		})
	}
}

func TestCodexExecutor_SeparatesStdoutStderr(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "mixed-codex")
	content := `#!/bin/sh
echo "final answer"
echo "debug log" >&2
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	complete, ok := events[0].(executor.CompleteEvent)
	if !ok {
		t.Fatalf("event type = %T, want CompleteEvent", events[0])
	}

	if len(complete.Evidence) != 2 {
		t.Fatalf("evidence count = %d, want 2 (output + logs)", len(complete.Evidence))
	}

	// First evidence should be stdout ("output" type).
	if complete.Evidence[0].Type != executor.EvidenceTypeOutput {
		t.Errorf("evidence[0].Type = %q, want %q", complete.Evidence[0].Type, executor.EvidenceTypeOutput)
	}
	if !strings.Contains(complete.Evidence[0].Content, "final answer") {
		t.Errorf("evidence[0].Content = %q, want to contain stdout", complete.Evidence[0].Content)
	}
	if strings.Contains(complete.Evidence[0].Content, "debug log") {
		t.Errorf("evidence[0].Content should not contain stderr: %q", complete.Evidence[0].Content)
	}

	// Second evidence should be stderr ("logs" type).
	if complete.Evidence[1].Type != executor.EvidenceTypeLogs {
		t.Errorf("evidence[1].Type = %q, want %q", complete.Evidence[1].Type, executor.EvidenceTypeLogs)
	}
	if !strings.Contains(complete.Evidence[1].Content, "debug log") {
		t.Errorf("evidence[1].Content = %q, want to contain stderr", complete.Evidence[1].Content)
	}
}

func TestCodexExecutor_NoStderr_SingleEvidence(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "clean-codex")
	content := `#!/bin/sh
echo "clean output"
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(t, ch)
	complete := events[0].(executor.CompleteEvent)

	if len(complete.Evidence) != 1 {
		t.Fatalf("evidence count = %d, want 1 (output only, no logs)", len(complete.Evidence))
	}
	if complete.Evidence[0].Type != executor.EvidenceTypeOutput {
		t.Errorf("evidence type = %q, want %q", complete.Evidence[0].Type, executor.EvidenceTypeOutput)
	}
}

func TestCodexExecutor_FailedExitSeparatesEvidence(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fail-mixed-codex")
	content := `#!/bin/sh
echo "partial output"
echo "error details" >&2
exit 1
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(t, ch)
	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}

	if len(failed.Evidence) != 2 {
		t.Fatalf("evidence count = %d, want 2", len(failed.Evidence))
	}
	if failed.Evidence[0].Type != executor.EvidenceTypeOutput {
		t.Errorf("evidence[0].Type = %q, want output", failed.Evidence[0].Type)
	}
	if failed.Evidence[1].Type != executor.EvidenceTypeLogs {
		t.Errorf("evidence[1].Type = %q, want logs", failed.Evidence[1].Type)
	}
}

func TestCodexExecutor_CompileTimeCheck(t *testing.T) {
	// This is validated by the var _ line in executor.go.
	// This test just documents the intent.
	var e executor.Executor = &CodexExecutor{}
	_ = e
}

// Prompt generation moved to the shared builder: see
// cliexec.TestBuildQuestPrompt (internal/executor/cliexec/questprompt_test.go).
// CodexExecutor.Execute feeds cliexec.BuildQuestPrompt(quest) to codex via
// stdin; TestCodexExecutor_MockScript covers that wiring end to end.

// TestWorkerAdapterFactory_ArgsAndModel verifies the worker-surface factory
// produces a streaming WorkerAdapter with the historical argv shape and
// that cfg.Model flows into `-m` (previously the worker construction in
// internal/cli silently dropped the model).
func TestWorkerAdapterFactory_ArgsAndModel(t *testing.T) {
	stub := func(file string) (string, error) {
		if file != "codex" {
			t.Errorf("lookPath called with %q, want codex", file)
		}
		return "/stub/codex", nil
	}

	factory := NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, stub)

	for _, tc := range []struct {
		model    string
		wantArgs []string
	}{
		{"", []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-"}},
		{"gpt-5.3-codex", []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "gpt-5.3-codex", "-"}},
	} {
		exec, err := factory(executor.ExecutorConfig{Name: "codex", Adapter: "codex", Model: tc.model})
		if err != nil {
			t.Fatalf("factory(model=%q): %v", tc.model, err)
		}
		cli, ok := exec.(*cliexec.CLIExecutor)
		if !ok {
			t.Fatalf("executor type = %T, want *cliexec.CLIExecutor", exec)
		}
		if cli.Binary != "/stub/codex" {
			t.Errorf("Binary = %q, want /stub/codex", cli.Binary)
		}
		if !cli.Stdin {
			t.Error("Stdin = false, want true (task spec via stdin)")
		}
		if cli.Verbosity != coreexecutor.VerbosityQuiet {
			t.Errorf("Verbosity = %v, want VerbosityQuiet", cli.Verbosity)
		}
		if len(cli.Args) != len(tc.wantArgs) {
			t.Fatalf("Args = %v, want %v", cli.Args, tc.wantArgs)
		}
		for i := range tc.wantArgs {
			if cli.Args[i] != tc.wantArgs[i] {
				t.Errorf("Args[%d] = %q, want %q", i, cli.Args[i], tc.wantArgs[i])
			}
		}
	}
}

// TestWorkerAdapterFactory_SandboxConfig verifies cfg.Sandbox flows into the
// worker argv's `sandbox_mode` override, and that an absent sandbox preserves the
// historical workspace-write default exactly. The internal/cli conversion
// used to drop ExecutorDefinition.Sandbox, so worker codex always ran
// workspace-write regardless of daemon.yaml.
func TestWorkerAdapterFactory_SandboxConfig(t *testing.T) {
	stub := func(file string) (string, error) { return "/stub/codex", nil }
	factory := NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, stub)

	for _, tc := range []struct {
		sandbox  string
		model    string
		wantArgs []string
	}{
		{"", "", []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-"}},
		{"read-only", "", []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="read-only"`, "-"}},
		{"danger-full-access", "gpt-5.3-codex", []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="danger-full-access"`, "-m", "gpt-5.3-codex", "-"}},
	} {
		exec, err := factory(executor.ExecutorConfig{Name: "codex", Adapter: "codex", Model: tc.model, Sandbox: tc.sandbox})
		if err != nil {
			t.Fatalf("factory(sandbox=%q): %v", tc.sandbox, err)
		}
		cli, ok := exec.(*cliexec.CLIExecutor)
		if !ok {
			t.Fatalf("executor type = %T, want a streaming CLI recipe", exec)
		}
		if len(cli.Args) != len(tc.wantArgs) {
			t.Fatalf("sandbox=%q: Args = %v, want %v", tc.sandbox, cli.Args, tc.wantArgs)
		}
		for i := range tc.wantArgs {
			if cli.Args[i] != tc.wantArgs[i] {
				t.Errorf("sandbox=%q: Args[%d] = %q, want %q", tc.sandbox, i, cli.Args[i], tc.wantArgs[i])
			}
		}
	}
}

// TestAdapterFactory_SandboxConfig verifies cfg.Sandbox flows into the
// in-process executor's SandboxMode (surface parity with the worker factory),
// and that an absent sandbox preserves the workspace-write default.
func TestAdapterFactory_SandboxConfig(t *testing.T) {
	stub := func(file string) (string, error) { return "/stub/codex", nil }
	factory := NewAdapterFactory(stub)

	for _, tc := range []struct {
		sandbox     string
		wantSandbox string
	}{
		{"", "workspace-write"},
		{"read-only", "read-only"},
	} {
		exec, err := factory(executor.ExecutorConfig{Name: "codex", Adapter: "codex", Sandbox: tc.sandbox})
		if err != nil {
			t.Fatalf("factory(sandbox=%q): %v", tc.sandbox, err)
		}
		ce, ok := exec.(*CodexExecutor)
		if !ok {
			t.Fatalf("executor type = %T, want *CodexExecutor", exec)
		}
		if got := ce.ConfiguredSandbox(); got != tc.wantSandbox {
			t.Errorf("sandbox=%q: ConfiguredSandbox() = %q, want %q", tc.sandbox, got, tc.wantSandbox)
		}
	}
}

// TestWorkerAdapterFactory_MissingBinary verifies the worker factory fails
// at creation time with a clear error when codex is not on PATH — identical
// gating to the in-process factory.
func TestWorkerAdapterFactory_MissingBinary(t *testing.T) {
	missing := func(file string) (string, error) {
		return "", fmt.Errorf("executable file not found in $PATH")
	}
	factory := NewWorkerAdapterFactory(coreexecutor.VerbosityDefault, missing)
	_, err := factory(executor.ExecutorConfig{Name: "codex", Adapter: "codex"})
	if err == nil {
		t.Fatal("expected error when codex binary is not on PATH")
	}
	if !strings.Contains(err.Error(), "codex not found on PATH") {
		t.Errorf("error = %q, want to contain 'codex not found on PATH'", err.Error())
	}
}
