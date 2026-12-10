package pi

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

// minimalQuest returns a Quest sufficient to drive Execute through
// the prompt-build path without touching nil sub-fields.
func minimalQuest() *executor.Quest {
	return &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    "task-token-test",
			Title: "Token Forwarding Test",
		},
	}
}

// The bound task capability is forwarded; inherited capabilities are not.
func TestExecutor_ForwardsBoundTaskToken(t *testing.T) {
	t.Setenv("WEFT_TASK_TOKEN", "ambient-marker")
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "mock-pi")
	content := `#!/bin/sh
printf '%s' "$WEFT_TASK_TOKEN" > ` + envFile + `
cat > /dev/null
` + executortest.PiStreamScript(executortest.PiSuccess("ok"))
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})

	quest := minimalQuest()
	quest.Credentials.TaskToken = "test-token-abc123"

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range ch {
	}

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "test-token-abc123" {
		t.Error("pi did not receive its bound task token")
	}
}

// TestExecutor_NoTokenLeavesEnvUnset verifies that an empty TaskToken
// does not export WEFT_TASK_TOKEN to the spawned process.
func TestExecutor_NoTokenLeavesEnvUnset(t *testing.T) {
	t.Setenv("WEFT_TASK_TOKEN", "ambient-marker")

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "mock-pi")
	content := `#!/bin/sh
if [ -z "${WEFT_TASK_TOKEN+x}" ]; then
  printf 'MISSING' > ` + envFile + `
else
  printf 'PRESENT:%s' "$WEFT_TASK_TOKEN" > ` + envFile + `
fi
cat > /dev/null
` + executortest.PiStreamScript(executortest.PiSuccess("ok"))
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})

	quest := minimalQuest() // Credentials.TaskToken empty

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range ch {
	}

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "MISSING" {
		t.Errorf("WEFT_TASK_TOKEN should be unset when empty, got %q", string(got))
	}
}

// TestExecutor_TokenNotLogged asserts the delegated token never reaches
// slog output regardless of log level.
func TestExecutor_TokenNotLogged(t *testing.T) {
	prevLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	dir := t.TempDir()
	script := filepath.Join(dir, "mock-pi")
	content := `#!/bin/sh
cat > /dev/null
` + executortest.PiStreamScript(executortest.PiSuccess("ok"))
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})

	const sentinel = "leak-sentinel-zzz999"
	quest := minimalQuest()
	quest.Credentials.TaskToken = sentinel

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range ch {
	}

	if strings.Contains(buf.String(), sentinel) {
		t.Errorf("delegated token leaked into slog output: %s", buf.String())
	}
}
