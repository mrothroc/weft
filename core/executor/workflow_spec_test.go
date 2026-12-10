package executor

import (
	"encoding/json"
	"testing"
)

func TestWorkflowSpec_JSONRoundTrip(t *testing.T) {
	spec := &WorkflowSpec{
		ProcessName: "software-engineering",
		ProcessYAML: "states:\n  - name: design\n",
		StartState:  "needs_design",
		TargetState: "completed",
	}

	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal WorkflowSpec: %v", err)
	}

	var got WorkflowSpec
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal WorkflowSpec: %v", err)
	}

	if got.ProcessName != spec.ProcessName {
		t.Errorf("ProcessName = %q, want %q", got.ProcessName, spec.ProcessName)
	}
	if got.ProcessYAML != spec.ProcessYAML {
		t.Errorf("ProcessYAML = %q, want %q", got.ProcessYAML, spec.ProcessYAML)
	}
	if got.StartState != spec.StartState {
		t.Errorf("StartState = %q, want %q", got.StartState, spec.StartState)
	}
	if got.TargetState != spec.TargetState {
		t.Errorf("TargetState = %q, want %q", got.TargetState, spec.TargetState)
	}
}

func TestTaskLease_WithWorkflow_JSONRoundTrip(t *testing.T) {
	lease := TaskLease{
		LeaseToken: "tok-123",
		TaskID:     "task-456",
		TaskSpec:   json.RawMessage(`{"description":"do stuff"}`),
		Contract: TaskContract{
			RevisionBudget: 3,
			GateNames:      []string{"design", "code"},
			WorkspaceMode:  "git-clone",
		},
		RequiredEngine: "claude",
		Workflow: &WorkflowSpec{
			ProcessName: "software-engineering",
			StartState:  "needs_design",
			TargetState: "completed",
		},
	}

	data, err := json.Marshal(lease)
	if err != nil {
		t.Fatalf("marshal TaskLease: %v", err)
	}

	var got TaskLease
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal TaskLease: %v", err)
	}

	if got.Workflow == nil {
		t.Fatal("Workflow is nil after round-trip")
	}
	if got.Workflow.ProcessName != "software-engineering" {
		t.Errorf("Workflow.ProcessName = %q, want %q", got.Workflow.ProcessName, "software-engineering")
	}
	if got.Workflow.StartState != "needs_design" {
		t.Errorf("Workflow.StartState = %q, want %q", got.Workflow.StartState, "needs_design")
	}
	if got.Workflow.TargetState != "completed" {
		t.Errorf("Workflow.TargetState = %q, want %q", got.Workflow.TargetState, "completed")
	}
}

func TestTaskLease_WithoutWorkflow_JSONRoundTrip(t *testing.T) {
	lease := TaskLease{
		LeaseToken: "tok-789",
		TaskID:     "task-101",
		TaskSpec:   json.RawMessage(`{"description":"simple task"}`),
		Contract: TaskContract{
			RevisionBudget: 1,
		},
	}

	data, err := json.Marshal(lease)
	if err != nil {
		t.Fatalf("marshal TaskLease: %v", err)
	}

	// Verify "workflow" key is absent from JSON when nil.
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	if _, exists := m["workflow"]; exists {
		t.Error("workflow key should be absent from JSON when Workflow is nil")
	}

	var got TaskLease
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal TaskLease: %v", err)
	}

	if got.Workflow != nil {
		t.Errorf("Workflow should be nil, got %+v", got.Workflow)
	}
}

func TestWorkflowSpec_OmitEmptyFields(t *testing.T) {
	spec := WorkflowSpec{
		ProcessName: "deploy",
	}

	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}

	if _, exists := m["process_yaml"]; exists {
		t.Error("process_yaml should be omitted when empty")
	}
	if _, exists := m["start_state"]; exists {
		t.Error("start_state should be omitted when empty")
	}
	if _, exists := m["target_state"]; exists {
		t.Error("target_state should be omitted when empty")
	}
}
