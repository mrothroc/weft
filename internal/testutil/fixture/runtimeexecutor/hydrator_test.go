package runtimeexecutor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/fixture"
)

func TestFixtureHydrator_Hydrate(t *testing.T) {
	widget := fixture.NewWidget("w-1", "Alpha", "green")
	payload, err := json.Marshal(widget)
	if err != nil {
		t.Fatalf("marshal widget: %v", err)
	}

	quest, err := NewHydrator().Hydrate(context.Background(), map[string]any{
		"work_item_kind":    fixture.EntityKindWidget,
		"work_item_payload": json.RawMessage(payload),
	})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	if quest.Task.ID != "w-1" || quest.Task.Title != "Alpha" || quest.Task.Status != fixture.WidgetStatusPending {
		t.Fatalf("quest task = %#v", quest.Task)
	}
	if got := quest.Context.Extra["widget.color"]; got != "green" {
		t.Fatalf("widget.color = %v, want green", got)
	}
	if got := quest.Context.Extra["widget.status"]; got != fixture.WidgetStatusPending {
		t.Fatalf("widget.status = %v, want %s", got, fixture.WidgetStatusPending)
	}
}

func TestFixtureHydrator_WrongKind(t *testing.T) {
	_, err := NewHydrator().Hydrate(context.Background(), map[string]any{
		"work_item_kind":    "other",
		"work_item_payload": []byte(`{}`),
	})
	if err == nil {
		t.Fatal("Hydrate error = nil, want wrong kind error")
	}
	if !strings.Contains(err.Error(), `fixture hydrator: unexpected kind "other"`) {
		t.Fatalf("Hydrate error = %v", err)
	}
}

func TestFixtureHydrator_MalformedPayload(t *testing.T) {
	_, err := NewHydrator().Hydrate(context.Background(), map[string]any{
		"work_item_kind":    fixture.EntityKindWidget,
		"work_item_payload": []byte(`{`),
	})
	if err == nil {
		t.Fatal("Hydrate error = nil, want decode error")
	}
	if !strings.Contains(err.Error(), "fixture hydrator: decode payload") {
		t.Fatalf("Hydrate error = %v", err)
	}
}
