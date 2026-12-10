package cliexec

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestCharacterization_ParentContextCancelNoTerminalEvent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sleep")
	}
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}

	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(200*time.Millisecond, cancel)
	defer func() {
		timer.Stop()
		cancel()
	}()

	e := &CLIExecutor{
		Binary:    sleepPath,
		Args:      []string{"30"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}

	start := time.Now()
	ch, err := e.Execute(ctx, "", newQuest("char-parent-cancel", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	elapsed := time.Since(start)

	if terminal != nil {
		t.Fatalf("parent context cancellation should not emit a terminal event; got %T: %+v", terminal, terminal)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("Execute did not return promptly after parent cancellation; elapsed=%v", elapsed)
	}
}

// TestCharacterization_WaitDelayBoundsGrandchildPipeHold asserts that when a
// parent process exits but a grandchild keeps stdout open, WaitDelay bounds
// how long we wait.
func TestCharacterization_WaitDelayBoundsGrandchildPipeHold(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "grandchild-pipe")
	content := `#!/bin/sh
sleep 30 &
exit 0
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	e := &CLIExecutor{
		Binary:    script,
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}

	start := time.Now()
	ch, err := e.Execute(context.Background(), "", newQuest("char-wait-delay", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	elapsed := time.Since(start)

	// Backed by execproc, we now use writer-based capture (cmd.Stdout/Stderr)
	// which allows cmd.Wait to apply execproc.CLIWaitDelay. We no longer
	// block on pipe-copy goroutines indefinitely.
	if elapsed > 15*time.Second {
		t.Fatalf("Execute did not return within WaitDelay bounds; elapsed=%v", elapsed)
	}
	if _, ok := terminal.(iexecutor.CompleteEvent); !ok {
		t.Fatalf("expected CompleteEvent from zero-exit parent process (WaitDelay-Success), got %T: %+v", terminal, terminal)
	}
}

func TestCliexec_ForwardsTaskTokenAsEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	t.Setenv("WEFT_TASK_TOKEN", "")
	if err := os.Unsetenv("WEFT_TASK_TOKEN"); err != nil {
		t.Fatalf("unsetting WEFT_TASK_TOKEN: %v", err)
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "token-capture")
	content := `#!/bin/sh
printf '%s' "$WEFT_TASK_TOKEN" > "$1"
cat > /dev/null
echo ok
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	e := &CLIExecutor{
		Binary:       script,
		Args:         []string{envFile},
		EnvAllowlist: []string{"PATH", "CHARACTERIZATION_ENGINE_MARKER"},
		Stdin:        true,
		Verbosity:    executor.VerbosityQuiet,
	}
	quest := newQuest("char-token", "noop")
	quest.Credentials.TaskToken = "char-token-123"

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	drain(t, ch)

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "char-token-123" {
		t.Fatalf("WEFT_TASK_TOKEN seen by child = %q, want char-token-123", string(got))
	}
}

func TestCliexec_NoTokenLeavesEnvUnset(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	t.Setenv("WEFT_TASK_TOKEN", "")
	if err := os.Unsetenv("WEFT_TASK_TOKEN"); err != nil {
		t.Fatalf("unsetting WEFT_TASK_TOKEN: %v", err)
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "token-capture")
	content := `#!/bin/sh
if [ -z "${WEFT_TASK_TOKEN+x}" ]; then
  printf 'MISSING' > "$1"
else
  printf 'PRESENT:%s' "$WEFT_TASK_TOKEN" > "$1"
fi
cat > /dev/null
echo ok
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	e := &CLIExecutor{
		Binary:       script,
		Args:         []string{envFile},
		EnvAllowlist: []string{"PATH", "CHARACTERIZATION_ENGINE_MARKER"},
		Stdin:        true,
		Verbosity:    executor.VerbosityQuiet,
	}
	quest := newQuest("char-token-missing", "noop") // no token

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	drain(t, ch)

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if string(got) != "MISSING" {
		t.Fatalf("WEFT_TASK_TOKEN should be missing when empty; got %q", string(got))
	}
}

func TestCliexec_TokenNotLogged(t *testing.T) {
	prevLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	shPath, _ := exec.LookPath("sh")

	e := &CLIExecutor{
		Binary:    shPath,
		Args:      []string{"-c", "cat > /dev/null"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}

	const sentinel = "leak-sentinel-zzz999"
	quest := newQuest("v1", "noop")
	quest.Credentials.TaskToken = sentinel

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	drain(t, ch)

	if strings.Contains(buf.String(), sentinel) {
		t.Errorf("delegated token leaked into slog output: %s", buf.String())
	}
}

func TestCharacterization_ExplicitEnvOptIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	t.Setenv("CHARACTERIZATION_ENGINE_MARKER", "cliexec-env-marker")

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "env-capture")
	content := `#!/bin/sh
printf '%s' "$CHARACTERIZATION_ENGINE_MARKER" > "$1"
cat > /dev/null
echo ok
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	e := &CLIExecutor{
		Binary:       script,
		Args:         []string{envFile},
		EnvAllowlist: []string{"PATH", "CHARACTERIZATION_ENGINE_MARKER"},
		Stdin:        true,
		Verbosity:    executor.VerbosityQuiet,
	}

	ch, err := e.Execute(context.Background(), "", newQuest("char-env", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	drain(t, ch)

	got, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading env capture: %v", err)
	}
	if strings.TrimSpace(string(got)) != "cliexec-env-marker" {
		t.Fatalf("child env marker = %q, want %q", strings.TrimSpace(string(got)), "cliexec-env-marker")
	}
}
