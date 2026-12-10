package runtimeexecutor

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/claude"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestSDLCHydrator_RenderedClaudePromptKeepsSDLCSections(t *testing.T) {
	const acceptanceCriteria = `**Behavioral:**
- go test ./... passes`

	store := &mockSDLCStore{
		tasks: map[string]*model.Task{
			"t1": {ID: "t1", Title: "Implement", AcceptanceCriteria: acceptanceCriteria, Status: model.TaskStatusTodo, ProjectID: "p1", ReleaseID: "r1"},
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
	prompt, err := claude.GeneratePrompt(quest)
	if err != nil {
		t.Fatalf("GeneratePrompt: %v", err)
	}
	for _, want := range []string{
		"## Acceptance Criteria",
		acceptanceCriteria,
		"## Verification Commands",
		"`go test ./...`",
		"## Project Context",
		"## Release Context",
		"## Design Document",
		"## Dependencies",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}
