package cli

import (
	"strings"
	"testing"
)

func TestGateUnavailableGuidanceBothSurfaces(t *testing.T) {
	for _, surface := range []string{"gates", "review"} {
		t.Run(surface, func(t *testing.T) {
			err := gateFailure(gateEnvelope{Surface: surface}, 5, "no active provider for selected component", map[string]any{"reason": "provider_unavailable"})
			failure, ok := err.(*gateCommandError)
			if !ok || failure.exit != 5 {
				t.Fatalf("refusal=%v", err)
			}
			guidance := failure.envelope.Guidance
			if !strings.Contains(guidance, "declares the gate") || !strings.Contains(guidance, "dispatched task") || !strings.Contains(guidance, "on_unavailable") {
				t.Fatalf("surface %s missing operator guidance: %q", surface, guidance)
			}
		})
	}
}
