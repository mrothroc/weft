package cliexec

import (
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/knowledge"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// promptSection is a fmt.Stringer used to exercise the Context.Extra
// rendering path (provider-injected prompt sections).
type promptSection string

func (p promptSection) String() string { return string(p) }

func acceptanceCriteriaHeading() string {
	return "## Acceptance " + "Criteria"
}

func acceptanceCriteriaSection(body string) string {
	return acceptanceCriteriaHeading() + "\n" + body
}

func TestPrependNamedResultInstruction(t *testing.T) {
	const rule = "Commit your changes locally on the current branch; do not push."
	for _, tc := range []struct{ name, description, want string }{
		{"empty", "", rule},
		{"request", "Update the fixture.\n", rule + "\nUpdate the fixture.\n"},
		{"legacy workflow", "Stage guidance\n  " + rule + "\r\n\nTask description", "Stage guidance\n  " + rule + "\r\n\nTask description"},
		{"inline quote", "Discuss \"" + rule + "\"", rule + "\nDiscuss \"" + rule + "\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PrependNamedResultInstruction(tc.description)
			if got != tc.want || PrependNamedResultInstruction(got) != got {
				t.Fatalf("named-result instruction got %q, want stable %q", got, tc.want)
			}
		})
	}
}

func TestBuildQuestPrompt(t *testing.T) {
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			ID:          "task-1",
			Title:       "Test Task",
			Description: "A test description",
			Status:      "in_progress",
			Priority:    "medium",
		},
		RenderedSections: []string{acceptanceCriteriaSection("Tests pass")},
		Context: iexecutor.ExecutionContext{
			Extra: map[string]any{
				"provider.section": promptSection("## Provider Context\nMy provider context\n"),
				"plain.string":     "A plain string section",
			},
			Knowledge: []knowledge.ContextItem{
				{Title: "Decision A", Kind: "decision", Summary: "Chose X over Y"},
				{Title: "Doc B", Path: "docs/b.md"},
			},
		},
		Verification: []iexecutor.VerificationStep{
			{Command: "go test ./...", Description: "Run tests"},
			{Description: "Manually verify output"},
		},
		AgentGuide: "Follow the house style.",
	}

	prompt := BuildQuestPrompt(quest)

	checks := []string{
		"# Task: Test Task",
		"A test description",
		"Tests pass",
		"My provider context",
		"A plain string section",
		"- **Decision A** [decision]: Chose X over Y",
		"- **Doc B**: docs/b.md",
		"`go test ./...` -- Run tests",
		"- Manually verify output",
		"Follow the house style.",
	}
	for _, want := range checks {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q\nprompt:\n%s", want, prompt)
		}
	}
}

func TestBuildQuestPrompt_MinimalQuest(t *testing.T) {
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{Title: "Bare", Status: "queued", Priority: "low"},
	}
	prompt := BuildQuestPrompt(quest)
	if !strings.Contains(prompt, "# Task: Bare") {
		t.Errorf("prompt missing title header: %q", prompt)
	}
	if strings.Contains(prompt, "## Description") || strings.Contains(prompt, acceptanceCriteriaHeading()) {
		t.Errorf("prompt should omit empty sections: %q", prompt)
	}
}

func TestBuildQuestPrompt_RenderedSectionByteParity(t *testing.T) {
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			Title:       "Parity",
			Description: "Describe the work",
			Status:      "in_progress",
			Priority:    "high",
		},
		RenderedSections: []string{acceptanceCriteriaSection("AC")},
	}

	got := BuildQuestPrompt(quest)
	want := "# Task: Parity\n\n" +
		"## Description\nDescribe the work\n\n" +
		acceptanceCriteriaSection("AC") + "\n\n" +
		"## Status\n- **Current**: in_progress\n- **Priority**: high\n\n"
	if got != want {
		t.Fatalf("prompt mismatch\nwant:\n%q\ngot:\n%q", want, got)
	}
}

func TestBuildQuestPrompt_LimitsSection(t *testing.T) {
	// A passed deadline stays deterministic; the revision line is quest data.
	deadline := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			Title:       "Limits",
			Description: "pace the work",
			Status:      "in_progress",
			Priority:    "high",
		},
		Revision: &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect"},
		Limits:   iexecutor.RunLimits{Deadline: deadline, RevisionUsed: 1, RevisionLimit: 3},
	}

	prompt := BuildQuestPrompt(quest)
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

func TestBuildQuestPrompt_OmitsProviderSectionsWhenNoneRendered(t *testing.T) {
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			Title:       "No sections",
			Description: "Host must not render missing provider sections",
			Status:      "in_progress",
			Priority:    "medium",
		},
	}

	prompt := BuildQuestPrompt(quest)
	if strings.Contains(prompt, acceptanceCriteriaHeading()) {
		t.Fatalf("prompt rendered an absent provider section:\n%s", prompt)
	}
}
