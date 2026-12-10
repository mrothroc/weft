package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
)

// EventSink is the single reporting boundary for one admitted run. Deliver must
// return a matching accepted receipt only after the named operation is acknowledged.
// Required failures stop further workflow effects; diagnostic failures do not.
// The private captured binding travels in ctx, never in the public envelope.
// Physical writers must fence the captured grant against their acquisition
// authority atomically; public correlation labels never authorize a mutation.
// A legacy receipt attests its reporter operation, not a durable event journal.
// Implementations must respect cancellation and must not recursively emit events.
type EventSink interface {
	Deliver(context.Context, RunEvent) (EventReceipt, error)
}

// EventReceipt distinguishes legacy acknowledgment from durable journaling.
type EventReceipt struct {
	EventID   string    `json:"event_id"`
	Sequence  uint64    `json:"sequence"`
	Accepted  bool      `json:"accepted"`
	Guarantee string    `json:"guarantee"`
	Event     *RunEvent `json:"event,omitempty"`
}

// SinkDeliveryError preserves the failed event identity and underlying cause.
type SinkDeliveryError struct {
	Kind, EventID, Durability string
	Err                       error
}

func (e *SinkDeliveryError) Error() string {
	// Existing outcome reasons display the reporter's cause. Delivery identity
	// remains available through the typed fields rather than replacing that text.
	if e.Err != nil {
		return e.Err.Error()
	}

	return fmt.Sprintf("run event %s delivery failed (%s)", e.Kind, e.Durability)
}
func (e *SinkDeliveryError) Unwrap() error { return e.Err }

// RunEventDurability fixes the minimum class for core reporting operations.
func RunEventDurability(kind string) string {
	switch kind {
	case OutsideDecisionSelected, OutsideDecisionDeliveryConfirmed, "run_state_mutation", "lease_ack", "state_ack", "progress", "gate_evaluation", "gate_verdict", "audit", "terminal_outcome", "checkpoint_clear", "workspace_disposition", "recovery_hold":
		return "required"
	default:
		return "best-effort"
	}
}

// ValidateEventReceipt refuses uncertainty rather than fabricating acknowledgment.
func ValidateEventReceipt(event RunEvent, receipt EventReceipt) error {
	if !receipt.Accepted || receipt.EventID != event.EventID || receipt.Sequence != event.Sequence || receipt.Guarantee == "" {
		return errors.New("missing or mismatched event acknowledgment")
	}
	if receipt.Event != nil {
		a, err := canonicalRunEventJSON(event)
		if err != nil {
			return err
		}
		b, err := canonicalRunEventJSON(*receipt.Event)
		if err != nil {
			return err
		}
		if !bytes.Equal(a, b) {
			return errors.New("receipt changed frozen event")
		}
	}
	return nil
}
