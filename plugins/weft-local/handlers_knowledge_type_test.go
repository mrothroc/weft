package weftlocal

import (
	"context"
	"encoding/json"
	"testing"
)

// TestKnowledgeTypeThreadsThroughDecideAndSearch is the positive control for the
// two `type` parameters retired from the paramcontract baseline (the knowledge
// suppressions that were deleted when those parameters were wired):
//
//   - knowledge.decide `type` must reach model.CreateDecision so the persisted
//     decision carries the caller-supplied decision_type. The schema advertises
//     the field as `type`, but the handler's local knowledgeParams struct used to
//     tag it `decision_type`, so the value was silently dropped. The read-back
//     below goes through `knowledge get` — an independent surface from the decide
//     response — so an echo in the decide envelope cannot satisfy it.
//   - knowledge.search `type` must reach storage.DecisionFilter.DecisionType
//     so a typed search is filtered. The SearchItems asserted below carry
//     `rationale` because searchKnowledge only returns items whose rationale is
//     non-empty (an empty rationale is skipped), so the fixture sets one.
func TestKnowledgeTypeThreadsThroughDecideAndSearch(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	res, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
		"action": "create", "name": "knowledge-type fixture",
	}))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &proj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	if proj.ID == "" {
		t.Fatalf("project create did not return an id: %s", res)
	}

	decide := func(title, decisionType string) string {
		t.Helper()
		res, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"action":      "decide",
			"project_id":  proj.ID,
			"title":       title,
			"description": title + " description",
			"type":        decisionType,
			"rationale":   "recorded by the knowledge type positive control",
			"decided_by":  "agent",
		}))
		if err != nil {
			t.Fatalf("knowledge decide %q: %v", title, err)
		}
		var got struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res, &got); err != nil {
			t.Fatalf("unmarshal knowledge decide %q: %v", title, err)
		}
		if got.ID == "" {
			t.Fatalf("knowledge decide did not return an id: %s", res)
		}
		return got.ID
	}

	type knowledgeSearchItem struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Rationale string `json:"rationale"`
	}
	type knowledgeSearch struct {
		Items      []knowledgeSearchItem `json:"items"`
		TotalCount int                   `json:"total_count"`
		CorpusSize int                   `json:"corpus_size"`
	}

	// Seed both decisions before searching. SearchKnowledge only returns items
	// whose `rationale` is non-empty, so every fixture decision carries one.
	archID := decide("architectural marker decision", "architectural")
	featID := decide("feature marker decision", "feature")

	// Independent read-back via `knowledge get`: the assertion reads the
	// persisted record, not the decide response echoing its input.
	res, err = p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "get", "decision_id": archID,
	}))
	if err != nil {
		t.Fatalf("knowledge get: %v", err)
	}
	var decision struct {
		ID           string `json:"id"`
		DecisionType string `json:"decision_type"`
	}
	if err := json.Unmarshal(res, &decision); err != nil {
		t.Fatalf("unmarshal knowledge get: %v", err)
	}
	if decision.DecisionType != "architectural" {
		t.Errorf("persisted decision_type = %q, want architectural (decide dropped `type`)", decision.DecisionType)
	}
	if decision.ID != archID {
		t.Errorf("knowledge get id = %q, want %q", decision.ID, archID)
	}

	// Typed search: the architectural filter must keep the architectural
	// decision and exclude the feature one. A second decision with a DIFFERENT
	// type exists so the filter has something to exclude: without it, a search
	// that ignored `type` entirely would return the same single row and pass.
	res, err = p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "search", "project_id": proj.ID, "query": "marker", "type": "architectural",
	}))
	if err != nil {
		t.Fatalf("knowledge search: %v", err)
	}
	var filtered knowledgeSearch
	if err := json.Unmarshal(res, &filtered); err != nil {
		t.Fatalf("unmarshal knowledge search: %v", err)
	}
	if len(filtered.Items) != 1 {
		t.Fatalf("typed search returned %d items, want 1: %s", len(filtered.Items), res)
	}
	if filtered.Items[0].ID != archID {
		t.Errorf("typed search id = %q, want the architectural decision %q", filtered.Items[0].ID, archID)
	}
	if filtered.Items[0].Rationale == "" {
		t.Errorf("typed search item rationale is empty; fixture depends on a non-empty rationale: %s", res)
	}
	for _, item := range filtered.Items {
		if item.ID == featID {
			t.Errorf("typed search leaked the feature decision %q", item.ID)
		}
	}

	// Instrument control: the same search WITHOUT `type` must return BOTH rows,
	// so the assertion above is measuring the filter rather than an empty
	// universe.
	res, err = p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "search", "project_id": proj.ID, "query": "marker",
	}))
	if err != nil {
		t.Fatalf("untyped search: %v", err)
	}
	var unfiltered knowledgeSearch
	if err := json.Unmarshal(res, &unfiltered); err != nil {
		t.Fatalf("unmarshal untyped search: %v", err)
	}
	if len(unfiltered.Items) != 2 {
		t.Errorf("untyped search returned %d items, want 2: %s", len(unfiltered.Items), res)
	}
}
