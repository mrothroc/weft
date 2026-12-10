package codex

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
)

// TestCodexExecutor_ForwardsTaskTokenAsEnv verifies that when the
// Quest carries a non-empty Credentials.TaskToken, the spawned
// codex process receives it as the WEFT_TASK_TOKEN env var (R5).
func TestCodexExecutor_ForwardsTaskTokenAsEnv(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "mock-codex")
	// Mock script writes the WEFT_TASK_TOKEN value to a file so the test
	// can assert what the child process saw.
	content := `#!/bin/sh
printf '%s' "$WEFT_TASK_TOKEN" > ` + envFile + `
cat > /dev/null
echo ok
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	quest := testQuest()
	quest.Credentials.TaskToken = "test-token-abc123"

	ch, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	collectEvents(t, ch) // drain; we only care about the side-effect file

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "test-token-abc123" {
		t.Errorf("WEFT_TASK_TOKEN seen by child = %q, want %q", string(got), "test-token-abc123")
	}
}

// TestCodexExecutor_NoTokenLeavesEnvUnset verifies that when the quest
// has an empty Credentials.TaskToken, the spawned codex process does NOT
// have WEFT_TASK_TOKEN in its environment. We must explicitly unset any
// inherited value in the test process so the assertion is meaningful.
func TestCodexExecutor_NoTokenLeavesEnvUnset(t *testing.T) {
	t.Setenv("WEFT_TASK_TOKEN", "") // make sure we don't leak from this process
	if err := os.Unsetenv("WEFT_TASK_TOKEN"); err != nil {
		t.Fatalf("unsetting WEFT_TASK_TOKEN: %v", err)
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "mock-codex")
	// Mock prints "MISSING" if WEFT_TASK_TOKEN is unset, otherwise the value.
	content := `#!/bin/sh
if [ -z "${WEFT_TASK_TOKEN+x}" ]; then
  printf 'MISSING' > ` + envFile + `
else
  printf 'PRESENT:%s' "$WEFT_TASK_TOKEN" > ` + envFile + `
fi
cat > /dev/null
echo ok
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	quest := testQuest() // Credentials.TaskToken is empty by default

	ch, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	collectEvents(t, ch)

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "MISSING" {
		t.Errorf("WEFT_TASK_TOKEN should be unset when empty, got %q", string(got))
	}
}

// TestCodexExecutor_TokenNotLogged verifies the delegated token never
// reaches slog output. We replace the default logger with a buffer-backed
// JSON handler at Debug level (the most verbose path), run an execution,
// and assert the captured log bytes do not contain the token value.
func TestCodexExecutor_TokenNotLogged(t *testing.T) {
	prevLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	dir := t.TempDir()
	script := filepath.Join(dir, "mock-codex")
	content := `#!/bin/sh
cat > /dev/null
echo ok
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	const sentinel = "leak-sentinel-zzz999"
	quest := testQuest()
	quest.Credentials.TaskToken = sentinel

	ch, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	collectEvents(t, ch)

	if strings.Contains(buf.String(), sentinel) {
		t.Errorf("delegated token leaked into slog output: %s", buf.String())
	}
}
