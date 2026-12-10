package workflow

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/worker"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func TestPromptContextExtractor_Extract_NestedTaskEnvelope(t *testing.T) {
	acceptance := "  Publish api/spec.yaml\n"
	spec := mustJSON(t, map[string]any{
		"task": map[string]any{
			"title":               "Quest Title",
			"description":         "Quest body",
			"acceptance_criteria": acceptance,
		},
	})
	got := NewPromptContextExtractor().Extract(spec)
	want := worker.PromptFields{
		Title:           "Quest Title",
		Description:     "Quest body",
		Acceptance:      acceptance,
		AcceptanceBlock: "## Acceptance Criteria\n" + strings.TrimSpace(acceptance),
	}
	if got != want {
		t.Errorf("Extract = %+v, want %+v", got, want)
	}
}

func TestPromptContextExtractor_Extract_ContextExtraAcceptanceWins(t *testing.T) {
	spec := mustJSON(t, map[string]any{
		"context": map[string]any{
			"extra": map[string]any{
				AcceptanceCriteriaExtraKey: "canonical",
			},
		},
		"task": map[string]any{
			"title":               "Quest Title",
			"description":         "Quest body",
			"acceptance_criteria": "legacy nested",
		},
		"acceptance_criteria": "legacy flat",
	})
	got := NewPromptContextExtractor().Extract(spec)
	want := worker.PromptFields{
		Title:           "Quest Title",
		Description:     "Quest body",
		Acceptance:      "canonical",
		AcceptanceBlock: "## Acceptance Criteria\ncanonical",
	}
	if got != want {
		t.Errorf("Extract = %+v, want %+v", got, want)
	}
}

func TestPromptContextExtractor_Extract_NoAcceptanceBlockWithoutCriteria(t *testing.T) {
	spec := mustJSON(t, map[string]any{
		"task": map[string]any{
			"title":       "Quest Title",
			"description": "Quest body",
		},
	})
	got := NewPromptContextExtractor().Extract(spec)
	want := worker.PromptFields{Title: "Quest Title", Description: "Quest body"}
	if got != want {
		t.Errorf("Extract = %+v, want %+v", got, want)
	}
}

func TestPromptContextExtractor_Extract_FlatTaskFields(t *testing.T) {
	spec := mustJSON(t, map[string]any{
		"task_id":             "T1",
		"task_title":          "Flat Title",
		"task_description":    "Flat body",
		"acceptance_criteria": "- do x",
	})
	got := NewPromptContextExtractor().Extract(spec)
	if got.Title != "Flat Title" || got.Description != "Flat body" || got.Acceptance != "- do x" {
		t.Errorf("Extract flat = %+v", got)
	}
}

func TestPromptContextExtractor_Extract_CamelCaseAcceptanceFallback(t *testing.T) {
	spec := mustJSON(t, map[string]any{
		"task": map[string]any{
			"title":              "T",
			"description":        "D",
			"acceptanceCriteria": "camelCase AC",
		},
	})
	got := NewPromptContextExtractor().Extract(spec)
	if got.Acceptance != "camelCase AC" {
		t.Errorf("Acceptance = %q, want camelCase AC", got.Acceptance)
	}
}

func TestPromptContextExtractor_Extract_InvalidJSON(t *testing.T) {
	got := NewPromptContextExtractor().Extract([]byte("not json"))
	if (got != worker.PromptFields{}) {
		t.Errorf("Extract(invalid) = %+v, want zero", got)
	}
}

// TestPromptContextExtractor_Augment_NestedTaskEnvelope verifies the augmented
// description lands in spec.task.description, with id/title backfilled only
// when absent (byte-identical to the former core quest branch).
func TestPromptContextExtractor_Augment_NestedTaskEnvelope(t *testing.T) {
	spec := mustJSON(t, map[string]any{
		"task":    map[string]any{"title": "Existing"},
		"process": map[string]any{"current_state": "implement"},
	})
	out := NewPromptContextExtractor().Augment(spec, "T9", "Backfill", "PREAMBLE\n\n---\n\nbody")

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	task := got["task"].(map[string]any)
	if task["description"] != "PREAMBLE\n\n---\n\nbody" {
		t.Errorf("description = %v", task["description"])
	}
	if task["id"] != "T9" {
		t.Errorf("id = %v, want backfilled T9", task["id"])
	}
	if task["title"] != "Existing" {
		t.Errorf("title = %v, want preserved Existing", task["title"])
	}
}

// TestPromptContextExtractor_Augment_FlatTaskFields verifies the augmented
// description lands in spec.task_description, matching the former flat branch.
func TestPromptContextExtractor_Augment_FlatTaskFields(t *testing.T) {
	spec := mustJSON(t, map[string]any{
		"task_description": "old body",
	})
	out := NewPromptContextExtractor().Augment(spec, "T1", "Title", "NEW")

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["task_description"] != "NEW" {
		t.Errorf("task_description = %v", got["task_description"])
	}
	if got["task_id"] != "T1" {
		t.Errorf("task_id = %v, want backfilled T1", got["task_id"])
	}
	if got["task_title"] != "Title" {
		t.Errorf("task_title = %v, want backfilled Title", got["task_title"])
	}
}

// TestPromptContextExtractor_Augment_Default verifies an unrecognised spec gets
// a fresh task envelope with id always set and title set when present.
func TestPromptContextExtractor_Augment_Default(t *testing.T) {
	spec := mustJSON(t, map[string]any{"other": "field"})
	out := NewPromptContextExtractor().Augment(spec, "T5", "DT", "DESC")

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	task := got["task"].(map[string]any)
	if task["id"] != "T5" || task["title"] != "DT" || task["description"] != "DESC" {
		t.Errorf("default task = %+v", task)
	}
	if got["other"] != "field" {
		t.Errorf("unrelated field dropped: %+v", got)
	}
}

func TestPromptContextExtractor_Augment_InvalidJSONReturnsInput(t *testing.T) {
	in := []byte("not json")
	out := NewPromptContextExtractor().Augment(in, "T1", "T", "D")
	if string(out) != string(in) {
		t.Errorf("Augment(invalid) = %q, want input unchanged", out)
	}
}

var _ worker.PromptContextExtractor = (*PromptContextExtractor)(nil)
