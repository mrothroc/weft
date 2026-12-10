package daemon

import (
	"encoding/json"
	"testing"
)

func TestBuildHydrationContext_FullPopulation(t *testing.T) {
	payload := json.RawMessage(`{"id":"w-1"}`)
	contextMap := BuildHydrationContext(WorkItem{
		Key:      "w-1",
		Kind:     "widget",
		Engine:   "test-engine",
		Priority: 3,
		Payload:  payload,
		Metadata: map[string]string{"color": "green"},
	})

	if got, _ := contextMap["work_item_key"].(string); got != "w-1" {
		t.Fatalf("work_item_key = %q, want w-1", got)
	}
	if got, _ := contextMap["work_item_kind"].(string); got != "widget" {
		t.Fatalf("work_item_kind = %q, want widget", got)
	}
	if got, _ := contextMap["work_item_engine"].(string); got != "test-engine" {
		t.Fatalf("work_item_engine = %q, want test-engine", got)
	}
	if got, _ := contextMap["work_item_priority"].(int); got != 3 {
		t.Fatalf("work_item_priority = %d, want 3", got)
	}
	metadata, ok := contextMap["work_item_metadata"].(map[string]string)
	if !ok {
		t.Fatalf("work_item_metadata type = %T, want map[string]string", contextMap["work_item_metadata"])
	}
	if metadata["color"] != "green" {
		t.Fatalf("metadata[color] = %q, want green", metadata["color"])
	}
}

func TestBuildHydrationContext_EmptyEngineOmitted(t *testing.T) {
	contextMap := BuildHydrationContext(WorkItem{Key: "w-1"})
	if _, ok := contextMap["work_item_engine"]; ok {
		t.Fatal("work_item_engine present for empty engine")
	}
}

func TestBuildHydrationContext_MetadataCloneOnCopy(t *testing.T) {
	item := WorkItem{
		Key:      "w-1",
		Metadata: map[string]string{"color": "green"},
	}
	contextMap := BuildHydrationContext(item)
	contextMap["work_item_metadata"].(map[string]string)["color"] = "blue"

	next := BuildHydrationContext(item)
	metadata := next["work_item_metadata"].(map[string]string)
	if metadata["color"] != "green" {
		t.Fatalf("metadata[color] = %q, want green", metadata["color"])
	}
}

func TestBuildHydrationContext_PayloadPreserved(t *testing.T) {
	payload := json.RawMessage(`{"id":"w-1","color":"green"}`)
	contextMap := BuildHydrationContext(WorkItem{Payload: payload})

	got, ok := contextMap["work_item_payload"].(json.RawMessage)
	if !ok {
		t.Fatalf("work_item_payload type = %T, want json.RawMessage", contextMap["work_item_payload"])
	}
	if string(got) != string(payload) {
		t.Fatalf("work_item_payload = %s, want %s", got, payload)
	}
}

func TestBuildHydrationContext_PayloadCloneOnCopy(t *testing.T) {
	item := WorkItem{Payload: json.RawMessage(`{"id":"w-1"}`)}
	contextMap := BuildHydrationContext(item)
	contextMap["work_item_payload"].(json.RawMessage)[0] = '['

	next := BuildHydrationContext(item)
	got := next["work_item_payload"].(json.RawMessage)
	if string(got) != `{"id":"w-1"}` {
		t.Fatalf("work_item_payload = %s, want original payload", got)
	}
}
