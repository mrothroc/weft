package weftlocal

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/provenance"
)

// reviewProvenanceResponse is the subset of a review response envelope that
// carries the normalized source-provenance block. It mirrors the shape
// code.review already emits (source + review_source + the top-level scalar
// duplicates provider/mode/trust/review_kind) so releases.review and
// designs.review are asserted against the same contract.
type reviewProvenanceResponse struct {
	Source             string                `json:"source"`
	StructuralReviewID string                `json:"structural_review_id"`
	DesignRevision     any                   `json:"design_revision"`
	ReviewSource       provenance.SourceInfo `json:"review_source"`
	Provider           string                `json:"provider"`
	Mode               string                `json:"mode"`
	Trust              string                `json:"trust"`
	ReviewKind         string                `json:"review_kind"`
	PluginSource       string                `json:"plugin_source"`
}

// assertLocalReviewProvenance checks that a review response carries the full
// normalized local provenance block (matching code.review): the exact producer
// label plus the derived provider/mode/trust hints, both as top-level scalars
// and nested under review_source. wantKind is the review-kind label the gate
// name should have resolved to (e.g. "plan" for a plan review).
func assertLocalReviewProvenance(t *testing.T, label string, raw json.RawMessage, wantKind string) {
	t.Helper()
	var resp reviewProvenanceResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("%s: unmarshal provenance: %v\nraw: %s", label, err, raw)
	}

	// Top-level scalar block (the CLI formatter reads these directly).
	checks := []struct {
		field string
		got   string
		want  string
	}{
		{"source", resp.Source, "local"},
		{"provider", resp.Provider, "weft-local"},
		{"mode", resp.Mode, "local"},
		{"trust", resp.Trust, "deterministic"},
		{"review_kind", resp.ReviewKind, wantKind},
		{"plugin_source", resp.PluginSource, "weft-local"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Fatalf("%s: %s = %q, want %q; raw: %s", label, c.field, c.got, c.want, raw)
		}
	}

	// Nested review_source struct (cloud consumers read the full struct). It
	// must be present and internally consistent with the scalars, proving the
	// bare `source: local` was replaced by NormalizeSource output.
	if resp.ReviewSource.Source != "local" {
		t.Fatalf("%s: review_source.source = %q, want %q; raw: %s", label, resp.ReviewSource.Source, "local", raw)
	}
	if resp.ReviewSource.Provider != "weft-local" {
		t.Fatalf("%s: review_source.provider = %q, want %q; raw: %s", label, resp.ReviewSource.Provider, "weft-local", raw)
	}
	if resp.ReviewSource.Mode != "local" {
		t.Fatalf("%s: review_source.mode = %q, want %q; raw: %s", label, resp.ReviewSource.Mode, "local", raw)
	}
	if resp.ReviewSource.Trust != "deterministic" {
		t.Fatalf("%s: review_source.trust = %q, want %q; raw: %s", label, resp.ReviewSource.Trust, "deterministic", raw)
	}
	if resp.ReviewSource.ReviewKind != wantKind {
		t.Fatalf("%s: review_source.review_kind = %q, want %q; raw: %s", label, resp.ReviewSource.ReviewKind, wantKind, raw)
	}
}

// TestReleaseReview_EmitsNormalizedProvenance is the plan-review half of the
// provenance-unification contract: releases.review must emit the same full
// NormalizeSource block code.review does (not a bare source:local), with the
// review kind resolved to "plan".
func TestReleaseReview_EmitsNormalizedProvenance(t *testing.T) {
	p := testPlugin(t)

	projectID := liveID(t, liveCall(t, p, "projects", map[string]any{
		"action": "create",
		"name":   "release-review-provenance",
	}))
	releaseID := liveID(t, liveCall(t, p, "releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v1.0",
	}))
	liveCall(t, p, "tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Build walking skeleton",
	})

	raw := liveCall(t, p, "releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	})
	assertLocalReviewProvenance(t, "releases.review", raw, "plan")
}

// TestDesignReview_EmitsNormalizedProvenance is the design-review half of the
// provenance-unification contract: designs.review must emit the same full
// NormalizeSource block code.review does, with the review kind resolved to
// "design".
func TestDesignReview_EmitsNormalizedProvenance(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	seedDesignForReviewFindings(t, p, ctx, taskID, incompleteDesignReviewContent())

	raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
		"action":  "review",
		"task_id": taskID,
	}))
	if err != nil {
		t.Fatalf("designs review: %v", err)
	}
	assertLocalReviewProvenance(t, "designs.review", raw, "design")
	var review reviewProvenanceResponse
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if review.StructuralReviewID == "" || review.DesignRevision == nil {
		t.Fatalf("review provenance lost revision binding: %s", raw)
	}

}

func TestReleaseReviewTrain_EmitsNormalizedProvenance(t *testing.T) {
	p := testPlugin(t)

	projectID := liveID(t, liveCall(t, p, "projects", map[string]any{
		"action": "create",
		"name":   "train-review-provenance",
	}))
	releaseID := liveID(t, liveCall(t, p, "releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v1.0",
		"labels":     "train:review-prov",
	}))
	liveCall(t, p, "tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Build walking skeleton",
	})

	raw := liveCall(t, p, "releases", map[string]any{
		"action":      "review_train",
		"train_label": "review-prov",
	})
	assertLocalReviewProvenance(t, "releases.review_train", raw, "plan")

	var aggregate struct {
		Count   int               `json:"count"`
		Results []json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(raw, &aggregate); err != nil {
		t.Fatalf("releases.review_train: unmarshal aggregate: %v\nraw: %s", err, raw)
	}
	if aggregate.Count != 1 {
		t.Fatalf("releases.review_train: count = %d, want 1; raw: %s", aggregate.Count, raw)
	}
	if len(aggregate.Results) != 1 {
		t.Fatalf("releases.review_train: len(results) = %d, want 1; raw: %s", len(aggregate.Results), raw)
	}

	for _, rawEntry := range aggregate.Results {
		var entry struct {
			Source       string                 `json:"source"`
			Provider     string                 `json:"provider"`
			Mode         string                 `json:"mode"`
			Trust        string                 `json:"trust"`
			ReviewKind   string                 `json:"review_kind"`
			ReviewSource *provenance.SourceInfo `json:"review_source"`
		}
		if err := json.Unmarshal(rawEntry, &entry); err != nil {
			t.Fatalf("releases.review_train entry: unmarshal provenance: %v\nraw entry: %s", err, rawEntry)
		}

		if entry.Source != "local" {
			t.Fatalf("releases.review_train entry: source = %q, want %q; raw entry: %s", entry.Source, "local", rawEntry)
		}
		if entry.Provider != "weft-local" {
			t.Fatalf("releases.review_train entry: provider = %q, want %q; raw entry: %s", entry.Provider, "weft-local", rawEntry)
		}
		if entry.Mode != "local" {
			t.Fatalf("releases.review_train entry: mode = %q, want %q; raw entry: %s", entry.Mode, "local", rawEntry)
		}
		if entry.Trust != "deterministic" {
			t.Fatalf("releases.review_train entry: trust = %q, want %q; raw entry: %s", entry.Trust, "deterministic", rawEntry)
		}
		if entry.ReviewKind != "plan" {
			t.Fatalf("releases.review_train entry: review_kind = %q, want %q; raw entry: %s", entry.ReviewKind, "plan", rawEntry)
		}
		if entry.ReviewSource == nil {
			t.Fatalf("releases.review_train entry: review_source is nil; raw entry: %s", rawEntry)
		}
		if entry.ReviewSource.Source != "local" {
			t.Fatalf("releases.review_train entry: review_source.source = %q, want %q; raw entry: %s", entry.ReviewSource.Source, "local", rawEntry)
		}
		if entry.ReviewSource.Provider != "weft-local" {
			t.Fatalf("releases.review_train entry: review_source.provider = %q, want %q; raw entry: %s", entry.ReviewSource.Provider, "weft-local", rawEntry)
		}
		if entry.ReviewSource.Mode != "local" {
			t.Fatalf("releases.review_train entry: review_source.mode = %q, want %q; raw entry: %s", entry.ReviewSource.Mode, "local", rawEntry)
		}
		if entry.ReviewSource.Trust != "deterministic" {
			t.Fatalf("releases.review_train entry: review_source.trust = %q, want %q; raw entry: %s", entry.ReviewSource.Trust, "deterministic", rawEntry)
		}
		if entry.ReviewSource.ReviewKind != "plan" {
			t.Fatalf("releases.review_train entry: review_source.review_kind = %q, want %q; raw entry: %s", entry.ReviewSource.ReviewKind, "plan", rawEntry)
		}
	}
}
