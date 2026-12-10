package weftlocal

import (
	"context"
	"encoding/json"
	"testing"
)

// TestJourneysCRUD is an alias for the journeys subtest,
// allowing `go test -run TestJourneysCRUD` per acceptance criteria.
func TestJourneysCRUD(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	// Create.
	result, err := p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
		"action":      "create",
		"name":        "Alias Journey",
		"description": "Test via alias",
	}))
	if err != nil {
		t.Fatalf("create journey: %v", err)
	}
	var journey struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(result, &journey); err != nil {
		t.Fatalf("unmarshal journey: %v", err)
	}
	if journey.Name != "Alias Journey" {
		t.Errorf("expected name %q, got %q", "Alias Journey", journey.Name)
	}
	if journey.ID == "" {
		t.Fatal("expected non-empty journey ID")
	}

	// Get.
	_, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
		"action": "get",
		"id":     journey.ID,
	}))
	if err != nil {
		t.Fatalf("get journey: %v", err)
	}

	// List.
	_, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
		"all_projects": true,
		"action":       "list",
	}))
	if err != nil {
		t.Fatalf("list journeys: %v", err)
	}

	// Update.
	_, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
		"action": "update",
		"id":     journey.ID,
		"name":   "Updated Alias",
		"status": "completed",
	}))
	if err != nil {
		t.Fatalf("update journey: %v", err)
	}

	// Delete.
	_, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
		"action": "delete",
		"id":     journey.ID,
	}))
	if err != nil {
		t.Fatalf("delete journey: %v", err)
	}

	// Verify deleted.
	_, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
		"action": "get",
		"id":     journey.ID,
	}))
	if err == nil {
		t.Fatal("expected error after delete")
	}
}
