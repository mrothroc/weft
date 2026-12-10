package executor

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
)

// OutsideDecisionPublisher is attached only by ownership-cutover composition.
// Prepare freezes private retry data before selection authorization and must not
// issue an effect or move the grant into settlement. Publish
// independently fences the current grant; prior selection grants no effect right.
// A lost reply is reconciled from exact historical receipts, never a new report.
type OutsideDecisionPublisher interface {
	Prepare(context.Context, string, string, EscalationEvent) (OutsideDecisionSelection, error)
	Publish(context.Context, RunEvent, OutsideDecisionSelection) (OutsideDecisionConfirmation, error)
}

// DeliverOutsideDecision is the opt-in physical reporting seam for RunFinalizer.
// It accepts only its frozen prepared capability, and uses the admitted session's
// sequence for both facts. No existing TaskSource is automatically wrapped.
func DeliverOutsideDecision(ctx context.Context, session *RunEventSession, publisher OutsideDecisionPublisher, event EscalationEvent) error {
	prepared := preparedRunEventFromContext(ctx)
	if prepared == nil || publisher == nil || session == nil || prepared.payload.Kind != TerminalReportEscalate {
		return errors.New("outside decision lacks finalizer preparation")
	}
	p := TerminalPayload{Kind: TerminalReportEscalate, Event: event, Diagnostic: prepared.payload.Diagnostic, ProcessDrain: CloneDrainEvidence(prepared.payload.ProcessDrain)}
	if err := validatePreparedRunEvent(ctx, p); err != nil {
		return err
	}
	outcome, eventID := uuid.NewString(), uuid.NewString()
	selected, err := publisher.Prepare(ctx, outcome, eventID, event)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(selected)
	if err != nil {
		return err
	}
	if _, err = DecodeOutsideDecisionSelected(raw); err != nil {
		return err
	}
	if selected.OutcomeID != outcome {
		return errors.New("outside decision changed prepared outcome")
	}
	receipt, err := session.Deliver(ctx, RunEvent{EventID: eventID, Kind: OutsideDecisionSelected, Payload: raw})
	if err != nil {
		return err
	}
	if receipt.Guarantee != OutsideDecisionFactGuarantee || receipt.Event == nil {
		return errors.New("outside decision selection is not durable")
	}
	confirmed, err := publisher.Publish(ctx, *receipt.Event, selected)
	if err != nil {
		return err
	}
	raw, err = json.Marshal(confirmed)
	if err != nil {
		return err
	}
	if _, err = DecodeOutsideDecisionConfirmation(raw); err != nil {
		return err
	}
	if confirmed.OutcomeID != outcome || confirmed.SelectedEventID != eventID || confirmed.SelectedRequestDigest != selected.RequestDigest || confirmed.ProviderNamespace != selected.ProviderNamespace {
		return errors.New("outside decision confirmation differs from selection")
	}
	_, err = session.Deliver(ctx, RunEvent{Kind: OutsideDecisionDeliveryConfirmed, Payload: raw})
	return err
}
