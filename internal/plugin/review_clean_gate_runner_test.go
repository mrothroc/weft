package plugin

import (
	"context"
	"testing"

	coreGate "wefthq.dev/weft/core/gate"
)

func TestReviewCleanGateRunner_RunLocal_AlwaysPasses(t *testing.T) {
	runner := NewReviewCleanGateRunner()

	result, err := runner.RunLocal(context.Background(), "review_clean", coreGate.StageOutput{})
	if err != nil {
		t.Fatalf("RunLocal: %v", err)
	}
	if result == nil {
		t.Fatal("result = nil, want non-nil")
	}
	if !result.Passed {
		t.Fatal("Passed = false, want true")
	}
	if result.GateName != "review_clean" {
		t.Fatalf("GateName = %q, want %q", result.GateName, "review_clean")
	}
}

func TestReviewCleanGateRunner_RunLocal_PreservesGateName(t *testing.T) {
	runner := NewReviewCleanGateRunner()

	result, err := runner.RunLocal(context.Background(), "custom_gate", coreGate.StageOutput{})
	if err != nil {
		t.Fatalf("RunLocal: %v", err)
	}
	if result == nil {
		t.Fatal("result = nil, want non-nil")
	}
	if result.GateName != "custom_gate" {
		t.Fatalf("GateName = %q, want %q", result.GateName, "custom_gate")
	}
}
