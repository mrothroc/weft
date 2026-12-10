package executor

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/knowledge"
)

func TestQuest_RoundTrip(t *testing.T) {
	quest := Quest{
		Task: TaskIdentity{
			ID: "t_123", Title: "Implement feature X", Description: "Build it",
			Status: "todo", Priority: "high",
		},
		Process: ProcessState{
			CurrentState: "todo", AvailableTransitions: []string{"claimed", "cancelled"},
			GateRequirements: []GateRequirement{
				{TransitionFrom: "design_ready", TransitionTo: "ready_for_implementation", GateType: "design_review"},
			},
		},
		Context: ExecutionContext{
			Knowledge: []knowledge.ContextItem{{ID: "d_001", Kind: "technical", Title: "Use JSON", Summary: "Simple"}},
			Extra:     map[string]any{"provider.context": "renderable context"},
		},
		Verification: []VerificationStep{
			{Command: "go test ./...", ExpectedExitCode: 0, Description: "All tests pass", Timeout: "2m"},
			{Description: "Manual review"},
		},
	}
	data, err := json.Marshal(quest)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Quest
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Task.ID != "t_123" {
		t.Errorf("Task.ID = %q, want %q", got.Task.ID, "t_123")
	}
	if got.Task.Title != "Implement feature X" {
		t.Errorf("Task.Title = %q", got.Task.Title)
	}
	if got.Process.CurrentState != "todo" {
		t.Errorf("Process.CurrentState = %q", got.Process.CurrentState)
	}
	if len(got.Process.AvailableTransitions) != 2 {
		t.Errorf("AvailableTransitions = %d, want 2", len(got.Process.AvailableTransitions))
	}
	if got.Context.Extra["provider.context"] != "renderable context" {
		t.Errorf("Extra[provider.context] = %q", got.Context.Extra["provider.context"])
	}
	if len(got.Verification) != 2 {
		t.Errorf("Verification = %d, want 2", len(got.Verification))
	}
	if got.Verification[0].Command != "go test ./..." {
		t.Errorf("Verification[0].Command = %q", got.Verification[0].Command)
	}
}

func TestQuest_EmptyOptionalFields(t *testing.T) {
	quest := Quest{Task: TaskIdentity{ID: "t_456", Title: "Simple task", Status: "todo"}}
	data, err := json.Marshal(quest)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Quest
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Task.ID != "t_456" {
		t.Errorf("Task.ID = %q", got.Task.ID)
	}
	if got.Context.Extra != nil {
		t.Error("expected empty extra context")
	}
}
