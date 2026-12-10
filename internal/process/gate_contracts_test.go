package process

import (
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestCoreGateResultReason(t *testing.T) {
	got := coreResultFromCoreGate("fixture", gate.GateResult{Reason: "missing evidence"})
	if got.Passed || got.GateName != "fixture" || got.Reason != "missing evidence" || len(got.Violations) != 0 {
		t.Fatalf("neutral verdict: %+v", got)
	}
}
