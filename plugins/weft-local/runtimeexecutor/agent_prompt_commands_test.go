package runtimeexecutor

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// weftCommandPattern matches an advertised weft subcommand invocation, e.g.
// "weft tasks get" or "weft docs get". It is case-sensitive so prose about the
// product ("Weft") is not mistaken for a command.
var weftCommandPattern = regexp.MustCompile(`\bweft\s+[a-z]`)

// TestAgentGuideAdvertisesNoUnrunnableCommand pins the engine-facing contract:
// an engine workspace has no authenticated weft session, so a stock prompt must
// not advertise a command the engine cannot run. The context those commands
// used to point at (task identity, acceptance criteria, project/release/design/
// dependency context and hydrated knowledge) must instead be supplied as data
// in the same prompt.
func TestAgentGuideAdvertisesNoUnrunnableCommand(t *testing.T) {
	const acceptanceCriteria = `**Behavioral:**
- go test ./runtimeexecutor passes`

	store := &mockSDLCStore{
		tasks: map[string]*model.Task{
			"t1": {
				ID:                 "t1",
				Title:              "Implement the hydration pipeline",
				Description:        "Build the hydration pipeline end to end",
				AcceptanceCriteria: acceptanceCriteria,
				Status:             model.TaskStatusTodo,
				Priority:           "high",
				ProjectID:          "p1",
				ReleaseID:          "r1",
			},
			"t2": {ID: "t2", Title: "Prereq", Status: model.TaskStatusCompleted},
		},
		projects: map[string]*model.Project{"p1": {ID: "p1", Name: "Project", Description: "project desc"}},
		releases: map[string]*model.Release{"r1": {ID: "r1", Name: "v1", Description: "release desc", Status: "planned"}},
		designs:  map[string]*model.Design{"t1": {TaskID: "t1", Content: "design content"}},
		deps:     map[string][]model.TaskDependency{"t1": {{TaskID: "t1", DependsOnTaskID: "t2"}}},
	}

	quest, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	// This is the prompt a CLI engine without MCP tools receives (codex,
	// opencode), rendered by the shared builder those adapters use.
	prompt := cliexec.BuildQuestPrompt(quest)

	if match := weftCommandPattern.FindString(prompt); match != "" {
		line := promptLineContaining(prompt, match)
		t.Fatalf("prompt advertises a weft command the engine workspace cannot run: %q\nline: %s\n\nfull prompt:\n%s", match, line, prompt)
	}

	for _, want := range []string{
		quest.Task.Title,
		acceptanceCriteria,
		"## Acceptance Criteria",
		"## Project Context",
		"## Release Context",
		"## Design Document",
		"## Dependencies",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt is missing context that must be supplied as runner data %q:\n%s", want, prompt)
		}
	}
}

func promptLineContaining(prompt, needle string) string {
	for _, line := range strings.Split(prompt, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}
