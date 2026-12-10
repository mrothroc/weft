package worker

import (
	"fmt"
	"strings"
	"testing"
)

func TestBuildWorkflowPromptPreamble_PrerenderedBlockPreservesHistoricalBytes(t *testing.T) {
	tests := []struct {
		name       string
		acceptance string
	}{
		{
			name:       "multiline with surrounding whitespace",
			acceptance: " \n- pass go test ./core/worker/...\n- keep docs in sync\n ",
		},
		{
			name:       "empty",
			acceptance: "",
		},
		{
			name:       "whitespace only",
			acceptance: "  \n ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const (
				taskID      = "T123"
				title       = "Ship prompt rendering"
				description = "Touch core/worker/workflow_prompt.go and plugins/weft-local/workflow/prompt_context.go"
				statePrompt = "STATE PROMPT"
			)

			block := renderLegacyAcceptanceBlock(tt.acceptance)
			got := buildWorkflowPromptPreamble(taskID, title, description, block, statePrompt)
			want := oldBuildWorkflowPromptPreamble(taskID, title, description, tt.acceptance, statePrompt)
			if got != want {
				t.Fatalf("preamble mismatch\nwant:\n%q\ngot:\n%q", want, got)
			}
		})
	}
}

func legacyAcceptanceHeading() string {
	return "## Acceptance " + "Criteria"
}

func renderLegacyAcceptanceBlock(acceptance string) string {
	trimmed := strings.TrimSpace(acceptance)
	if trimmed == "" {
		return ""
	}
	return legacyAcceptanceHeading() + "\n" + trimmed
}

func oldBuildWorkflowPromptPreamble(taskID, title, description, acceptance, statePrompt string) string {
	var b strings.Builder

	if title != "" {
		b.WriteString("# Task: ")
		b.WriteString(title)
		b.WriteString("\n\n")
	}

	if trimmedAC := strings.TrimSpace(acceptance); trimmedAC != "" {
		b.WriteString(legacyAcceptanceHeading())
		b.WriteString("\n")
		b.WriteString(trimmedAC)
		b.WriteString("\n\n")
	}

	b.WriteString(workflowScopeFence)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "Assigned Task ID: %s\n", taskID)
	if title != "" {
		fmt.Fprintf(&b, "Assigned Task Title: %s\n", title)
	}

	paths := deriveWorkflowScopePaths(description)
	if len(paths) > 0 {
		b.WriteString("Likely In-Scope Files/Packages:\n")
		for _, path := range paths {
			fmt.Fprintf(&b, "- %s\n", path)
		}
	}

	if trimmed := strings.TrimSpace(statePrompt); trimmed != "" {
		b.WriteString("\n")
		b.WriteString(trimmed)
		b.WriteString("\n")
	}

	return strings.TrimSpace(b.String())
}
