package worker

import (
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// newGateInputRunner returns a WorkflowRunner using the neutral default
// prompt-context extractor (no plugin provider wired), which is the baseline
// these core tests exercise. Provider flat-task-field handling is covered by the
// plugin's extractor test.
func newGateInputRunner() *WorkflowRunner {
	return &WorkflowRunner{}
}

func TestBuildWorkflowGateInput_NestedTaskEnvelope(t *testing.T) {
	spec := map[string]any{
		"task": map[string]any{
			"id":          "T2",
			"title":       "Quest Title",
			"description": "Quest body",
		},
	}
	raw, _ := json.Marshal(spec)
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "T2", TaskSpec: raw}

	got := newGateInputRunner().buildWorkflowGateInput(lease, "/work")
	if got.Title != "Quest Title" {
		t.Errorf("Title = %q", got.Title)
	}
	if got.Description != "Quest body" {
		t.Errorf("Description = %q", got.Description)
	}
	if got.Acceptance != "" {
		t.Errorf("Acceptance = %q, want empty", got.Acceptance)
	}
}

func TestBuildWorkflowGateInput_NilLease(t *testing.T) {
	got := newGateInputRunner().buildWorkflowGateInput(nil, "/x")
	if got.Root != "/x" {
		t.Errorf("Root = %q, want /x", got.Root)
	}
	if got.Acceptance != "" {
		t.Errorf("expected empty acceptance, got %q", got.Acceptance)
	}
}

func TestBuildWorkflowGateInput_InvalidJSON(t *testing.T) {
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "T3", TaskSpec: []byte("not-json")}
	got := newGateInputRunner().buildWorkflowGateInput(lease, "/x")
	if got.Root != "/x" || got.TaskID != "T3" {
		t.Errorf("expected root + task id populated, got %+v", got)
	}
	if got.Acceptance != "" {
		t.Errorf("expected empty acceptance on bad json, got %q", got.Acceptance)
	}
}
