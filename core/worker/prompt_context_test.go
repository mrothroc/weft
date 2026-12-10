package worker

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestDefaultPromptContextExtractor_Extract_NestedTaskOnly(t *testing.T) {
	spec, _ := json.Marshal(map[string]any{
		"task": map[string]any{
			"title":       "T",
			"description": "D",
		},
	})
	got := DefaultPromptContextExtractor().Extract(spec)
	if got.Title != "T" || got.Description != "D" || got.Acceptance != "" {
		t.Errorf("Extract = %+v", got)
	}
}

// The neutral default deliberately does NOT recognise the flat task_* shape —
// that is provider vocabulary owned by the plugin extractor.
func TestDefaultPromptContextExtractor_Extract_IgnoresFlatFields(t *testing.T) {
	spec, _ := json.Marshal(map[string]any{
		"task_title":       "FlatTitle",
		"task_description": "FlatBody",
	})
	got := DefaultPromptContextExtractor().Extract(spec)
	if got.Title != "" || got.Description != "" {
		t.Errorf("default extractor should ignore flat task_* fields, got %+v", got)
	}
}

func TestDefaultPromptContextExtractor_Augment_NestedTask(t *testing.T) {
	spec, _ := json.Marshal(map[string]any{"task": map[string]any{"title": "Keep"}})
	out := DefaultPromptContextExtractor().Augment(spec, "ID1", "Backfill", "BODY")

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	task := got["task"].(map[string]any)
	if task["description"] != "BODY" || task["id"] != "ID1" || task["title"] != "Keep" {
		t.Errorf("augmented task = %+v", task)
	}
}

func TestDefaultPromptContextExtractor_Augment_InvalidReturnsInput(t *testing.T) {
	in := []byte("not json")
	out := DefaultPromptContextExtractor().Augment(in, "I", "T", "D")
	if string(out) != string(in) {
		t.Errorf("Augment(invalid) = %q, want unchanged", out)
	}
}

// TestWorkflowRunner_AugmentLease_UsesExtractor verifies the runner threads the
// configured extractor through the augment path and that the rendered preamble
// contains the title, scope fence, and per-state prompt.
func TestWorkflowRunner_AugmentLease_UsesExtractor(t *testing.T) {
	w := &WorkflowRunner{}
	spec, _ := json.Marshal(map[string]any{
		"task": map[string]any{
			"title":       "My Task",
			"description": "Do the thing in core/foo.go",
		},
	})
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "T42", TaskSpec: spec}

	got := w.augmentLeaseForWorkflowPrompt(lease, "STATE PROMPT")
	var out map[string]any
	if err := json.Unmarshal(got.TaskSpec, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	desc, _ := out["task"].(map[string]any)["description"].(string)
	for _, want := range []string{"# Task: My Task", "SCOPE:", "Assigned Task ID: T42", "STATE PROMPT", "core/foo.go", "Do the thing in core/foo.go"} {
		if !strings.Contains(desc, want) {
			t.Errorf("augmented description missing %q\n--- got ---\n%s", want, desc)
		}
	}
	if strings.Contains(desc, legacyAcceptanceHeading()) {
		t.Errorf("default extractor should not add an acceptance section\n--- got ---\n%s", desc)
	}
}

// TestBuildWorkflowPromptPreamble_Exported confirms the exported neutral
// preamble builder is byte-identical to the package-private one so an
// out-of-core extractor can reuse it.
func TestBuildWorkflowPromptPreamble_Exported(t *testing.T) {
	a := BuildWorkflowPromptPreamble("T1", "Title", "desc core/x.go", "AC", "sp")
	b := buildWorkflowPromptPreamble("T1", "Title", "desc core/x.go", "AC", "sp")
	if a != b {
		t.Errorf("exported preamble != private:\n%q\n%q", a, b)
	}
	if PrependWorkflowPrompt("body", "pre") != prependWorkflowPrompt("body", "pre") {
		t.Errorf("exported prepend != private")
	}
}
