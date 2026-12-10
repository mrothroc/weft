package executor

import (
	"errors"
	"testing"
)

func TestSinkRequiredReporterCauseText(t *testing.T) {
	kinds := []string{"lease_ack", "state_ack", "progress", "gate_evaluation", "gate_verdict", "audit", "terminal_outcome", "checkpoint_clear", "workspace_disposition"}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			cause := errors.New("reporter prerequisite refused: original reason with exact punctuation.")
			failure := &SinkDeliveryError{Kind: kind, EventID: "opaque-event", Durability: "required", Err: cause}
			if failure.Error() != cause.Error() {
				t.Fatalf("required %s masked original reporter text: %q", kind, failure.Error())
			}
			if !errors.Is(failure, cause) || failure.Kind != kind || failure.EventID != "opaque-event" || failure.Durability != "required" {
				t.Fatal("typed delivery identity or cause lost")
			}
		})
	}
}
