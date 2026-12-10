package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// PlacementTerminal projects a committed observation for CLI and MCP.
type PlacementTerminal struct {
	Kind               executor.TerminalReportKind          `json:"kind"`
	ProviderCompletion *executor.ProviderReportedCompletion `json:"provider_completion,omitempty"`
}

// PlacementTerminalObservationError is a receipt refusal for an accepted run.
// Only host-authored descriptions and the accepted run ID reach the caller.
type PlacementTerminalObservationError struct {
	runID string
	cause error
}

func (e *PlacementTerminalObservationError) Error() string {
	return fmt.Sprintf("accepted run %q: %s", e.runID, e.cause)
}

func (e *PlacementTerminalObservationError) Unwrap() error { return e.cause }

var errInvalidPlacementTerminalReceipt = errors.New("invalid placement terminal receipt")

const namedTerminalReadTimeout = 5 * time.Second

// observeNamedTerminal runs under the occurrence lock after workspace staging.
func (p *PreparedDispatch) observeNamedTerminal(ctx context.Context, journal *admissionstore.Store, params daemonproto.PlacementTerminalReceiptParams) (*PlacementTerminal, error) {
	providerID := p.named.snapshot.ProviderID
	if providerID == "" {
		return nil, nil // Legacy admission without durable provider attribution.
	}
	r := p.admission
	stored, found, err := journal.ReadPlacementTerminalObservation(ctx, r)
	if bindingErr := p.service.checkAdmissionBinding(); bindingErr != nil {
		return nil, bindingErr
	}
	if err != nil {
		return nil, nil
	}
	if found {
		if stored.ProviderID != providerID {
			return nil, &PlacementTerminalObservationError{r.Run.RunID, admissionstore.ErrObservationConflict}
		}
		return projectPlacementTerminal(stored), nil
	}

	wire, err := json.Marshal(params)
	if err != nil {
		return nil, nil
	}
	read, cancel := context.WithTimeout(ctx, namedTerminalReadTimeout)
	raw, err := p.named.call(read, daemonproto.MethodPlacementTerminalReceipt, wire)
	readErr := read.Err()
	cancel()
	if bindingErr := p.service.checkAdmissionBinding(); bindingErr != nil {
		return nil, bindingErr
	}
	if err != nil {
		var restart interface{ DaemonRestartRequired() bool }
		if errors.As(err, &restart) && restart.DaemonRestartRequired() {
			return nil, err
		}
		return nil, nil
	}
	if readErr != nil {
		return nil, nil
	}
	result, err := daemonproto.DecodePlacementTerminalReceiptResult(raw, params)
	if err != nil {
		return nil, &PlacementTerminalObservationError{r.Run.RunID, errInvalidPlacementTerminalReceipt}
	}
	if result.Receipt == nil {
		return nil, nil
	}

	event := result.Receipt.Event
	var payload executor.TerminalPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return nil, &PlacementTerminalObservationError{r.Run.RunID, errInvalidPlacementTerminalReceipt}
	}
	receiptDigest, err := placementReceiptDigest(raw)
	if err != nil {
		return nil, &PlacementTerminalObservationError{r.Run.RunID, errInvalidPlacementTerminalReceipt}
	}
	stored, err = journal.RecordPlacementTerminalObservation(ctx, r, admissionstore.PlacementTerminalObservation{
		RunID: event.RunID, Kind: payload.Kind, Attempt: event.Attempt, EventID: event.EventID, Sequence: event.Sequence,
		ReceiptDigest: receiptDigest, ReportedResult: result.ReportedResult, ProviderID: providerID,
		DedupNamespaceID: params.DedupNamespaceID, ObservedAt: p.service.admissionNow(),
	})
	if bindingErr := p.service.checkAdmissionBinding(); bindingErr != nil {
		return nil, bindingErr
	}
	if errors.Is(err, admissionstore.ErrObservationConflict) {
		return nil, &PlacementTerminalObservationError{r.Run.RunID, admissionstore.ErrObservationConflict}
	}
	if err != nil {
		return nil, nil
	}
	return projectPlacementTerminal(stored), nil
}

// Hash the original receipt and classification after wire validation. Echoed
// admission fields correlate the reply but do not identify the settled report.
func placementReceiptDigest(raw json.RawMessage) (string, error) {
	var report struct {
		Receipt        json.RawMessage `json:"receipt"`
		ReportedResult json.RawMessage `json:"reported_result,omitempty"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return "", err
	}
	wire, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	return daemonproto.DispatchRequestDigest(wire)
}

// Line is the one-line CLI rendering of a committed observation. It reports
// false when nothing settled was observed or the observation is incomplete.
func (t *PlacementTerminal) Line(runID string) (string, bool) {
	if t == nil {
		return "", false
	}
	switch t.Kind {
	case executor.TerminalReportComplete:
		if t.ProviderCompletion == nil {
			return "", false
		}
		return fmt.Sprintf("Run %s completed (reported by %s, delivery unverified)", runID, t.ProviderCompletion.ProviderID), true
	case executor.TerminalReportFail, executor.TerminalReportEscalate:
		return fmt.Sprintf("Run %s reported %s", runID, t.Kind), true
	}
	return "", false
}

func projectPlacementTerminal(stored admissionstore.PlacementTerminalObservation) *PlacementTerminal {
	out := &PlacementTerminal{Kind: stored.Kind}
	if stored.Kind == executor.TerminalReportComplete {
		out.ProviderCompletion = &executor.ProviderReportedCompletion{
			ProviderID: stored.ProviderID, Source: executor.ProviderCompletionSource,
			DeliveryEvidence: executor.ProviderCompletionDeliveryEvidence, ReportedResult: stored.ReportedResult,
		}
	}
	return out
}
