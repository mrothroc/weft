package weftlocal

import (
	"context"
	"encoding/json"
	"testing"
)

// TestDecisionsTypeThreadsThroughCreateAndList is the positive control for the
// two `type` parameters retired from the paramcontract baseline:
//
//   - decisions.create `type` must reach model.CreateDecision so the persisted
//     decision carries the caller-supplied decision_type. The schema advertises
//     the field as `type`, but the handler's local decisionParams struct used to
//     tag it `decision_type`, so the value was silently dropped. The read-back
//     below goes through `decisions get` — an independent surface from the
//     create response — so an echo in the create envelope cannot satisfy it.
//   - decisions.list `type` must reach storage.DecisionFilter.DecisionType so a
//     typed list is filtered. A second decision with a DIFFERENT type is created
//     so the filter has something to exclude: without it, a list handler that
//     ignored `type` entirely would return the same single row and pass.
func TestDecisionsTypeThreadsThroughCreateAndList(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	res, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
		"action": "create", "name": "decisions-type fixture",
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

	create := func(title, decisionType string) string {
		t.Helper()
		res, err := p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
			"action":     "create",
			"project_id": proj.ID,
			"title":      title,
			"type":       decisionType,
			"rationale":  "decisions-type fixture rationale",
			"decided_by": "human",
		}))
		if err != nil {
			t.Fatalf("create decision %q: %v", title, err)
		}
		var got struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res, &got); err != nil {
			t.Fatalf("unmarshal decision %q: %v", title, err)
		}
		if got.ID == "" {
			t.Fatalf("decision create did not return an id: %s", res)
		}
		return got.ID
	}

	archID := create("keep me", "architectural")
	create("filter me out", "feature")

	// Independent read-back: `decisions get` re-reads the persisted record, so
	// the assertion does not depend on the create response echoing its input.
	res, err = p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
		"action": "get", "decision_id": archID,
	}))
	if err != nil {
		t.Fatalf("get decision: %v", err)
	}
	var decision struct {
		ID           string `json:"id"`
		DecisionType string `json:"decision_type"`
	}
	if err := json.Unmarshal(res, &decision); err != nil {
		t.Fatalf("unmarshal decision get: %v", err)
	}
	if decision.DecisionType != "architectural" {
		t.Errorf("persisted decision_type = %q, want architectural (create dropped `type`)", decision.DecisionType)
	}

	// Typed list: the architectural filter must keep this decision and exclude
	// the feature one.
	res, err = p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
		"action": "list", "project_id": proj.ID, "type": "architectural",
	}))
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	var listed struct {
		Data []struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			DecisionType string `json:"decision_type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res, &listed); err != nil {
		t.Fatalf("unmarshal decision list: %v", err)
	}
	if len(listed.Data) != 1 {
		t.Fatalf("typed list returned %d decisions, want 1: %s", len(listed.Data), res)
	}
	if listed.Data[0].ID != archID {
		t.Errorf("typed list id = %q, want the architectural decision %q", listed.Data[0].ID, archID)
	}
	for _, d := range listed.Data {
		if d.DecisionType != "architectural" {
			t.Errorf("typed list leaked %q with decision_type %q", d.Title, d.DecisionType)
		}
	}

	// Instrument control: the same list WITHOUT `type` must return BOTH rows, so
	// the assertion above is measuring the filter rather than an empty universe.
	res, err = p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
		"action": "list", "project_id": proj.ID,
	}))
	if err != nil {
		t.Fatalf("unfiltered list: %v", err)
	}
	if err := json.Unmarshal(res, &listed); err != nil {
		t.Fatalf("unmarshal unfiltered list: %v", err)
	}
	if len(listed.Data) != 2 {
		t.Errorf("unfiltered list returned %d decisions, want 2: %s", len(listed.Data), res)
	}
}
