package claude

import (
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/internal/executor"
)

type promptSection string

func (s promptSection) String() string { return string(s) }

func acceptanceCriteriaHeading() string {
	return "## Acceptance " + "Criteria"
}

func acceptanceCriteriaSection(body string) string {
	return acceptanceCriteriaHeading() + "\n" + body
}

func TestGeneratePrompt_FullQuest(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          "t1",
			Title:       "Implement widget",
			Description: "Build the widget feature",
			Status:      "in_progress",
			Priority:    "high",
		},
		RenderedSections: []string{acceptanceCriteriaSection("Tests pass")},
		Context: executor.ExecutionContext{
			Knowledge: []knowledge.ContextItem{
				{Kind: "technical", Title: "Use REST", Summary: "simpler"},
			},
			Extra: map[string]any{
				"provider.section": promptSection("## Provider Context\nUse REST API pattern\n"),
			},
		},
		Verification: []executor.VerificationStep{
			{Command: "go test ./...", Description: "all tests pass"},
		},
		AgentGuide: "Use the provider guide.",
	}

	prompt, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}

	checks := []string{
		"Implement widget",
		"Build the widget feature",
		"Use the provider guide.",
		"Provider Context",
		"Use REST API pattern",
		"go test ./...",
	}
	for _, c := range checks {
		if !strings.Contains(prompt, c) {
			t.Errorf("prompt missing %q", c)
		}
	}
}

func TestGeneratePrompt_NoDesign(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          "t2",
			Title:       "Fix bug",
			Description: "Fix the null pointer",
			Status:      "in_progress",
			Priority:    "critical",
		},
	}

	prompt, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}

	if !strings.Contains(prompt, "Fix bug") {
		t.Error("prompt missing task title")
	}
	if strings.Contains(prompt, "Design Document") {
		t.Error("prompt should not have design section when no design")
	}
}

func TestGeneratePrompt_VerificationCommands(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    "t3",
			Title: "Add tests",
		},
		Verification: []executor.VerificationStep{
			{Command: "go test ./pkg/...", Description: "pkg tests"},
			{Command: "go vet ./...", Description: "vet passes"},
		},
	}

	prompt, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}

	if !strings.Contains(prompt, "go test ./pkg/...") {
		t.Error("prompt missing first verification command")
	}
	if !strings.Contains(prompt, "go vet ./...") {
		t.Error("prompt missing second verification command")
	}
}

func TestGeneratePrompt_NonEmpty(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t4", Title: "Minimal"},
	}

	prompt, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}

	if len(prompt) == 0 {
		t.Error("prompt should not be empty")
	}
}

func TestGeneratePrompt_RenderedSectionByteParity(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			Title:       "Parity",
			Description: "Describe the work",
			Status:      "in_progress",
			Priority:    "high",
		},
		RenderedSections: []string{acceptanceCriteriaSection("AC")},
	}

	got, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}
	want := "# Task: Parity\n\n" +
		"## Description\nDescribe the work\n\n" +
		acceptanceCriteriaSection("AC") + "\n\n" +
		"## Status\n- **Current**: in_progress\n- **Priority**: high\n\n"
	if got != want {
		t.Fatalf("prompt mismatch\nwant:\n%q\ngot:\n%q", want, got)
	}
}

// TestGeneratePrompt_TrailingNewlines pins the exact trailing bytes. The
// template must not contribute a newline of its own: a guide-less prompt ends
// at the section separator (one blank line, the same bytes as
// cliexec.BuildQuestPrompt), and an AgentGuide line is terminated by exactly
// one newline. The prompt reaches the Claude CLI on stdin
// (ClaudeCodeExecutor.Execute -> cliexec.Invocation.Stdin), so no transport
// needs a trailing newline.
func TestGeneratePrompt_TrailingNewlines(t *testing.T) {
	withoutGuide := &executor.Quest{
		Task: executor.TaskIdentity{
			Title:       "Fixture",
			Description: "- fixture prompt with spaces",
			Status:      "queued",
			Priority:    "normal",
		},
	}
	const body = "# Task: Fixture\n\n" +
		"## Description\n- fixture prompt with spaces\n\n" +
		"## Status\n- **Current**: queued\n- **Priority**: normal\n\n"

	got, err := GeneratePrompt(withoutGuide)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}
	if got != body {
		t.Fatalf("guide-less prompt mismatch\nwant:\n%q\ngot:\n%q", body, got)
	}

	withGuide := *withoutGuide
	withGuide.AgentGuide = "Use the provider guide."
	guide := body + withGuide.AgentGuide + "\n"

	got, err = GeneratePrompt(&withGuide)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}
	if got != guide {
		t.Fatalf("guide prompt mismatch\nwant:\n%q\ngot:\n%q", guide, got)
	}
}

func TestGeneratePrompt_LimitsSection(t *testing.T) {
	// A passed deadline is deterministic: it renders 0 remaining regardless of
	// the wall clock, while the revision line comes from the quest.
	deadline := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			Title:       "Limits",
			Description: "pace the work",
			Status:      "in_progress",
			Priority:    "high",
		},
		Revision: &executor.RevisionInfo{Attempt: 1, GateName: "inspect"},
		Limits:   executor.RunLimits{Deadline: deadline, RevisionUsed: 1, RevisionLimit: 3},
	}

	prompt, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}
	for _, want := range []string{
		"## Limits",
		"This attempt's deadline: 2000-01-01T00:00:00Z (about 0 min remaining at prompt time; the runner stops this attempt then)",
		"Revision rounds: 1 used, 2 remaining",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestGeneratePromptRendersRunnerTailOnce(t *testing.T) {
	quest := &executor.Quest{
		Task:     executor.TaskIdentity{Title: "One tail", Description: "do the work"},
		Revision: &executor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []executor.GateFinding{{Severity: "error", Message: "repair"}}},
		Limits:   executor.RunLimits{Deadline: time.Now().Add(42 * time.Minute), RevisionUsed: 1, RevisionLimit: 3},
	}
	prompt, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}
	if got := strings.Count(prompt, "## Limits"); got != 1 {
		t.Errorf("## Limits count = %d, want 1:\n%s", got, prompt)
	}
	if got := strings.Count(prompt, "BEGIN REVIEW DATA"); got != 1 {
		t.Errorf("BEGIN REVIEW DATA count = %d, want 1:\n%s", got, prompt)
	}
}

func TestGeneratePrompt_OmitsProviderSectionsWhenNoneRendered(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			Title:       "No sections",
			Description: "Host must not render missing provider sections",
			Status:      "in_progress",
			Priority:    "medium",
		},
	}

	prompt, err := GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}
	if strings.Contains(prompt, acceptanceCriteriaHeading()) {
		t.Fatalf("prompt rendered an absent provider section:\n%s", prompt)
	}
}
