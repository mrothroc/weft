package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func writeClaudeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mock-claude")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

func drainClaudeEvents(t *testing.T, ch <-chan executor.Event) []executor.Event {
	t.Helper()
	var events []executor.Event
	for ev := range ch {
		events = append(events, ev)
	}
	return events
}

func TestBuildArgs(t *testing.T) {
	tests := []struct {
		name   string
		config Config
		want   []string
	}{
		{
			name: "default",
			want: []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages"},
		},
		{
			name:   "with model",
			config: Config{Model: "sonnet"},
			want:   []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--model", "sonnet"},
		},
		{
			name:   "with max tokens",
			config: Config{MaxTokens: 4096},
			want:   []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--max-tokens", "4096"},
		},
		{
			name:   "with model and max tokens",
			config: Config{Model: "opus", MaxTokens: 8192},
			want:   []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--model", "opus", "--max-tokens", "8192"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildArgs(tt.config)
			if strings.Join(got, "\x00") != strings.Join(tt.want, "\x00") {
				t.Fatalf("buildArgs() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestClaudeCodeExecutor_ModelMaxTokenArgs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
: > "` + argsFile + `"
for arg do
  printf '%s\n' "$arg" >> "` + argsFile + `"
done
cat > /dev/null
echo "Implementation complete."
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	exec := NewClaudeCodeExecutor(Config{
		BinaryPath: script,
		Model:      "sonnet",
		MaxTokens:  4096,
		Timeout:    executortest.Timeout(),
	})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          "args-task",
			Title:       "PromptArgSentinel",
			Description: "PromptArgSentinel must go through stdin",
		},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	drainClaudeEvents(t, events)

	gotBytes, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read args file: %v", err)
	}
	got := strings.Split(strings.TrimSpace(string(gotBytes)), "\n")
	want := []string{"--print", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--model", "sonnet", "--max-tokens", "4096"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %#v, want %#v", got, want)
	}
	for _, arg := range got {
		if strings.Contains(arg, "PromptArgSentinel") {
			t.Fatalf("prompt text leaked into argv: %#v", got)
		}
	}
}

func TestClaudeCodeExecutor_StartFailure(t *testing.T) {
	exec := NewClaudeCodeExecutor(Config{
		BinaryPath: "/nonexistent/claude-binary",
		Timeout:    executortest.Timeout(),
	})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "start-failure-task", Title: "Start failure"},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got := drainClaudeEvents(t, events)
	if len(got) != 1 {
		t.Fatalf("events len = %d, want 1: %+v", len(got), got)
	}
	failed, ok := got[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event = %T %+v, want FailedEvent", got[0], got[0])
	}
	if failed.TaskID != "start-failure-task" {
		t.Fatalf("task id = %q, want start-failure-task", failed.TaskID)
	}
	if !strings.Contains(failed.Reason, "CLI execution failed") || !strings.Contains(failed.Reason, "claude") || strings.Contains(failed.Reason, "/nonexistent/claude-binary") {
		t.Fatalf("reason should mention start failure, got %q", failed.Reason)
	}
}
