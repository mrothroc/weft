package runtimeexecutor

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/fixture"
)

type FixtureHydrator struct{}

func NewHydrator() *FixtureHydrator {
	return &FixtureHydrator{}
}

func (h *FixtureHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	kind, _ := contextMap["work_item_kind"].(string)
	if kind != fixture.EntityKindWidget {
		return nil, fmt.Errorf("fixture hydrator: unexpected kind %q", kind)
	}

	payload, err := rawPayload(contextMap["work_item_payload"])
	if err != nil {
		return nil, err
	}
	var widget fixture.Widget
	if err := json.Unmarshal(payload, &widget); err != nil {
		return nil, fmt.Errorf("fixture hydrator: decode payload: %w", err)
	}

	return &executor.Quest{
		Task: executor.TaskIdentity{
			ID:     widget.ID,
			Title:  widget.Name,
			Status: widget.Status,
		},
		Context: executor.ExecutionContext{
			Extra: map[string]any{
				"widget.color":  widget.Color,
				"widget.status": widget.Status,
			},
		},
	}, nil
}

func rawPayload(value any) (json.RawMessage, error) {
	switch typed := value.(type) {
	case json.RawMessage:
		return typed, nil
	case []byte:
		return json.RawMessage(typed), nil
	default:
		return nil, fmt.Errorf("fixture hydrator: payload has type %T", value)
	}
}

var _ executor.Hydrator = (*FixtureHydrator)(nil)
