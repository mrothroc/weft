package claude

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestClaudeAdapterIntegration(t *testing.T) {
	// Create a mock claude script that reads prompt and outputs completion.
	dir := t.TempDir()
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
# Read prompt from stdin and echo completion
PROMPT=$(cat)

# Output something containing the task title
echo "Implementation complete."
echo "All tests pass."
echo "$PROMPT" | head -1
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	// Create a Quest with a rendered provider section.
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          "integration-task-1",
			Title:       "Implement feature X",
			Description: "Build feature X with full test coverage",
			Status:      "in_progress",
			Priority:    "high",
		},
		RenderedSections: []string{acceptanceCriteriaSection("**Behavioral:**\n- go test ./... passes")},
	}

	// Create the executor with mock binary.
	exec := NewClaudeCodeExecutor(Config{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), executortest.Timeout())
	defer cancel()

	events, err := exec.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var hasComplete bool
	var eventCount int
	for ev := range events {
		eventCount++
		switch e := ev.(type) {
		case executor.CompleteEvent:
			hasComplete = true
			if e.TaskID != "integration-task-1" {
				t.Errorf("task_id = %q, want %q", e.TaskID, "integration-task-1")
			}
		}
	}

	if !hasComplete {
		t.Error("expected at least one CompleteEvent")
	}
	if eventCount == 0 {
		t.Error("expected at least one event")
	}
}

func TestClaudeAdapterIntegration_PromptContainsTask(t *testing.T) {
	// Verify the mock claude receives a prompt containing the task title.
	dir := t.TempDir()
	outputFile := filepath.Join(dir, "prompt-received.txt")
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
# Save stdin prompt to file for verification, then output completion
cat > "` + outputFile + `"
echo "Implementation complete."
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    "prompt-check-task",
			Title: "Build Widget System",
		},
		AgentGuide: "Use the test runtime tools.",
	}

	exec := NewClaudeCodeExecutor(Config{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range events {
	}

	// Read the prompt that was passed to the mock.
	promptData, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatalf("reading prompt file: %v", err)
	}

	prompt := string(promptData)
	if len(prompt) == 0 {
		t.Fatal("prompt file is empty")
	}

	// Verify task title appears in prompt.
	if !contains(prompt, "Build Widget System") {
		t.Error("prompt should contain task title")
	}
	if !contains(prompt, "Use the test runtime tools.") {
		t.Error("prompt should contain agent guide")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsStr(s, substr))
}

func containsStr(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
