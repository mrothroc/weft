package claude

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// TestClaudeCodeExecutor_ForwardsTaskTokenAsEnv verifies that when the
// Quest carries a non-empty Credentials.TaskToken, the spawned
// claude process receives it as the WEFT_TASK_TOKEN env var (R5).
func TestClaudeCodeExecutor_ForwardsTaskTokenAsEnv(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
printf '%s' "$WEFT_TASK_TOKEN" > ` + envFile + `
cat > /dev/null
echo "Done."
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "task-token-1", Title: "Token Forwarding"},
	}
	quest.Credentials.TaskToken = "test-token-abc123"

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range events {
	}

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "test-token-abc123" {
		t.Errorf("WEFT_TASK_TOKEN seen by child = %q, want %q", string(got), "test-token-abc123")
	}
}

// TestClaudeCodeExecutor_NoTokenLeavesEnvUnset verifies that an empty
// TaskToken does not export WEFT_TASK_TOKEN to the child.
func TestClaudeCodeExecutor_NoTokenLeavesEnvUnset(t *testing.T) {
	if err := os.Unsetenv("WEFT_TASK_TOKEN"); err != nil {
		t.Fatalf("unsetting WEFT_TASK_TOKEN: %v", err)
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
if [ -z "${WEFT_TASK_TOKEN+x}" ]; then
  printf 'MISSING' > ` + envFile + `
else
  printf 'PRESENT:%s' "$WEFT_TASK_TOKEN" > ` + envFile + `
fi
cat > /dev/null
echo "Done."
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "task-token-2", Title: "No Token"},
	} // Credentials.TaskToken empty

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range events {
	}

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "MISSING" {
		t.Errorf("WEFT_TASK_TOKEN should be unset when empty, got %q", string(got))
	}
}

// TestClaudeCodeExecutor_TokenNotLogged asserts the delegated token never
// reaches slog output.
func TestClaudeCodeExecutor_TokenNotLogged(t *testing.T) {
	prevLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	dir := t.TempDir()
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
cat > /dev/null
echo "Done."
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})

	const sentinel = "leak-sentinel-zzz999"
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "task-token-3", Title: "Leak Check"},
	}
	quest.Credentials.TaskToken = sentinel

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range events {
	}

	if strings.Contains(buf.String(), sentinel) {
		t.Errorf("delegated token leaked into slog output: %s", buf.String())
	}
}
