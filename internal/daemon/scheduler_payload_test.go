package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/executor"
)

func TestQuestPayloadHydrator_RoundTrip(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:       "task-1",
			Title:    "do the thing",
			Status:   "in_progress",
			Priority: "high",
		},
	}
	payload := HydratedWorkPayload{
		Schema:   HydratedWorkPayloadSchema,
		TaskID:   "task-1",
		ScopeID:  "rel-1",
		Priority: "high",
		Quest:    quest,
		Decision: LeaseDecision{
			Mode:              "queue_selection",
			FrontierIDs:       []string{"rel-1"},
			Selector:          "scheduler.SelectWork",
			DependencyChecked: true,
		},
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	// Simulate BuildHydrationContext placing the payload under work_item_payload.
	item := WorkItem{Key: "task-1", Payload: payloadBytes}
	ctxMap := BuildHydrationContext(item)

	h := NewQuestPayloadHydrator()
	got, err := h.Hydrate(context.Background(), ctxMap)
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if got.Task.ID != "task-1" || got.Task.Title != "do the thing" {
		t.Fatalf("hydrated task = %+v, want id=task-1 title='do the thing'", got.Task)
	}
}

// TestQuestPayloadHydrator_DecodesMapShape covers the case where the
// payload was JSON-decoded on the wire into a map[string]any before reaching the
// hydrator (the cross-process shape).
func TestQuestPayloadHydrator_DecodesMapShape(t *testing.T) {
	raw := `{"schema":"` + HydratedWorkPayloadSchema + `","task_id":"t2","quest":{"task":{"id":"t2","title":"wire"}},"decision":{"mode":"queue_selection","dependency_checked":true}}`
	var asMap map[string]any
	if err := json.Unmarshal([]byte(raw), &asMap); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	ctxMap := map[string]any{"work_item_payload": asMap}

	got, err := NewQuestPayloadHydrator().Hydrate(context.Background(), ctxMap)
	if err != nil {
		t.Fatalf("Hydrate(map shape): %v", err)
	}
	if got.Task.ID != "t2" || got.Task.Title != "wire" {
		t.Fatalf("hydrated task = %+v, want id=t2 title=wire", got.Task)
	}
}

func TestQuestPayloadHydrator_MissingPayload(t *testing.T) {
	_, err := NewQuestPayloadHydrator().Hydrate(context.Background(), map[string]any{})
	if err == nil {
		t.Fatal("expected error when work_item_payload is absent")
	}
}

func TestQuestPayloadHydrator_MissingQuest(t *testing.T) {
	payloadBytes, _ := json.Marshal(HydratedWorkPayload{Schema: HydratedWorkPayloadSchema, TaskID: "t"})
	ctxMap := map[string]any{"work_item_payload": json.RawMessage(payloadBytes)}
	_, err := NewQuestPayloadHydrator().Hydrate(context.Background(), ctxMap)
	if err == nil {
		t.Fatal("expected error when payload has no quest")
	}
}

// TestQuestPayloadHydrator_RevisionAbsent pins that a context map without a
// top-level "revision" leaves the quest's Revision untouched.
func TestQuestPayloadHydrator_RevisionAbsent(t *testing.T) {
	got := asHydratePayload(t, map[string]any{"task": map[string]any{"id": "t"}}, nil)
	if got.Revision != nil {
		t.Fatalf("Revision = %+v, want nil when the context carries no revision", got.Revision)
	}
}

// TestQuestPayloadHydrator_RevisionPresent pins the regression the gated path
// relies on: the runtime injects a top-level "revision" into the lease TaskSpec
// between gate attempts, and the hydrator must lift it back onto the quest so
// the engine sees the prior findings.
func TestQuestPayloadHydrator_RevisionPresent(t *testing.T) {
	// The injected shape is a decoded map (the wire shape of a JSON-unmarshalled
	// TaskSpec), not raw bytes.
	revision := map[string]any{
		"attempt":   float64(2),
		"gate_name": "as-revision-gate",
		"findings": []any{
			map[string]any{"severity": "HIGH", "message": "fix the thing", "category": "completeness"},
		},
	}
	got := asHydratePayload(t, map[string]any{"task": map[string]any{"id": "t"}}, revision)
	if got.Revision == nil {
		t.Fatal("Revision = nil, want the injected revision lifted onto the quest")
	}
	if got.Revision.Attempt != 2 || got.Revision.GateName != "as-revision-gate" {
		t.Fatalf("Revision = %+v, want attempt=2 gate_name=as-revision-gate", got.Revision)
	}
	if len(got.Revision.Findings) != 1 || got.Revision.Findings[0].Message != "fix the thing" {
		t.Fatalf("Revision.Findings = %+v, want one finding with the injected message", got.Revision.Findings)
	}
}

// TestQuestPayloadHydrator_RevisionMalformed pins that a malformed revision is
// an error rather than silently dropped findings.
func TestQuestPayloadHydrator_RevisionMalformed(t *testing.T) {
	payloadBytes, _ := json.Marshal(HydratedWorkPayload{
		Schema: HydratedWorkPayloadSchema,
		TaskID: "t",
		Quest:  &executor.Quest{Task: executor.TaskIdentity{ID: "t"}},
	})
	ctxMap := map[string]any{
		"work_item_payload": json.RawMessage(payloadBytes),
		"revision":          "not-an-object",
	}
	if _, err := NewQuestPayloadHydrator().Hydrate(context.Background(), ctxMap); err == nil {
		t.Fatal("expected error when the context carries a malformed revision")
	}
}

// asHydratePayload builds a valid payload around the given quest fields,
// optionally with a top-level revision, and hydrates it.
func asHydratePayload(t *testing.T, quest map[string]any, revision any) *executor.Quest {
	t.Helper()
	payload := map[string]any{
		"schema":   HydratedWorkPayloadSchema,
		"task_id":  "t",
		"quest":    quest,
		"decision": map[string]any{"mode": "queue_selection", "dependency_checked": true},
	}
	ctxMap := map[string]any{"work_item_payload": payload}
	if revision != nil {
		ctxMap["revision"] = revision
	}
	got, err := NewQuestPayloadHydrator().Hydrate(context.Background(), ctxMap)
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	return got
}

var _ executor.Hydrator = (*QuestPayloadHydrator)(nil)
