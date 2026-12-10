package runcomposition

import (
	"context"
	"errors"
	"testing"
	"wefthq.dev/weft/core/gate"
)

func TestNeutralCapabilities(t *testing.T) {
	bundle := NewCapabilities(nil)
	if bundle.GateContexts == nil || any(bundle.GateContexts) != any(bundle.Gates) {
		t.Fatal("composition lost selected gate validator")
	}
	if bundle.Gates != bundle.GateRunner() || bundle.Prompts != bundle.PromptExtractor() {
		t.Fatal("composition replaced capabilities")
	}
	fields := bundle.Prompts.Extract([]byte(`{"task":{"title":"fixture","description":"neutral prompt"}}`))
	if fields.Title != "fixture" || fields.Description != "neutral prompt" {
		t.Fatalf("neutral prompt=%+v", fields)
	}
	result, err := bundle.Gates.RunGates(context.Background(), nil, gate.StageOutput{})
	if err != nil || !result.Accepted {
		t.Fatalf("empty roster refused: %v", err)
	}
	_, err = bundle.Gates.RunGates(context.Background(), []string{"fixture_unavailable"}, gate.StageOutput{})
	var unavailable *gate.EvaluationError
	if !errors.As(err, &unavailable) || unavailable.Reason != "provider_unavailable" {
		t.Fatalf("missing owner not refused: %v", err)
	}
}
