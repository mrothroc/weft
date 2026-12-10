package daemonproto

import (
	"bytes"
	"encoding/json"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
)

// PlacementTerminalReceiptParams is a read-side correlation reference from
// an authenticated admission. It carries no execution or mutation authority.
type PlacementTerminalReceiptParams struct {
	RunAdmission     executor.RunAdmission `json:"run_admission"`
	AdmissionKey     string                `json:"admission_key"`
	DedupNamespaceID string                `json:"dedup_namespace_id"`
}

type PlacementTerminalReceiptResult struct {
	PlacementTerminalReceiptParams
	// A null receipt explicitly indicates that no ordinary terminal is settled.
	Receipt        *executor.EventReceipt                `json:"receipt"`
	ReportedResult executor.ProviderResultClassification `json:"reported_result,omitempty"`
}

func DecodePlacementTerminalReceiptParams(raw json.RawMessage, expected PlacementTerminalReceiptParams) (PlacementTerminalReceiptParams, error) {
	var p PlacementTerminalReceiptParams
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return p, err
	}
	if !samePlacementReceiptIdentity(p, expected) {
		return p, invalidPlacementParams("terminal receipt request differs from accepted run")
	}
	return p, nil
}

func DecodePlacementTerminalReceiptResult(raw json.RawMessage, expected PlacementTerminalReceiptParams) (PlacementTerminalReceiptResult, error) {
	var wire struct {
		PlacementTerminalReceiptParams
		Receipt        json.RawMessage `json:"receipt"`
		ReportedResult json.RawMessage `json:"reported_result,omitempty"`
	}
	if err := decodePlacementObject(raw, &wire); err != nil {
		return PlacementTerminalReceiptResult{}, err
	}
	p := PlacementTerminalReceiptResult{PlacementTerminalReceiptParams: wire.PlacementTerminalReceiptParams}
	if len(wire.Receipt) == 0 || !samePlacementReceiptIdentity(p.PlacementTerminalReceiptParams, expected) {
		return p, invalidPlacementParams("terminal receipt does not match accepted run")
	}
	if len(wire.ReportedResult) > 0 && (json.Unmarshal(wire.ReportedResult, &p.ReportedResult) != nil || p.ReportedResult == "") {
		return p, invalidPlacementParams("invalid settled result classification")
	}
	if bytes.Equal(wire.Receipt, []byte("null")) {
		if p.ReportedResult != "" {
			return p, invalidPlacementParams("unsettled result classification")
		}
		return p, nil
	}
	// The existing RunEvent schema is open and validates its own extensions.
	// Close the receipt envelope, then let RunEvent decode the original event.
	fields, err := jsonstrict.Object(wire.Receipt, []string{"event_id", "sequence", "accepted", "guarantee", "event"}, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes))
	if err != nil || len(fields) != 5 || fields["event_id"] == nil || fields["sequence"] == nil || fields["accepted"] == nil || fields["guarantee"] == nil || fields["event"] == nil || json.Unmarshal(wire.Receipt, &p.Receipt) != nil {
		return p, invalidPlacementParams("invalid terminal event receipt")
	}
	event := p.Receipt.Event
	if event == nil || event.RunID != expected.RunAdmission.RunID || event.Kind != "terminal_outcome" ||
		executor.ValidateEventReceipt(*event, *p.Receipt) != nil {
		return p, invalidPlacementParams("invalid settled terminal event")
	}
	if !validPlacementTerminalPayload(event.Payload, p.ReportedResult) {
		return p, invalidPlacementParams("invalid settled terminal report")
	}
	return p, nil
}

// Use the existing TerminalPayload. The remaining members are the event
// projection emitted by executor's terminal event source.
func validPlacementTerminalPayload(raw json.RawMessage, reported executor.ProviderResultClassification) bool {
	var p struct {
		executor.TerminalPayload
		ResultReference        json.RawMessage            `json:"result_reference"`
		ResultAbsenceReason    string                     `json:"result_absence_reason,omitempty"`
		ResultValidation       string                     `json:"result_validation,omitempty"`
		ResultDirty            bool                       `json:"result_dirty,omitempty"`
		ResultObservationError string                     `json:"result_observation_error,omitempty"`
		ArtifactRecovery       *executor.ArtifactRecovery `json:"artifact_recovery,omitempty"`
	}
	if decodePlacementObject(raw, &p) != nil {
		return false
	}
	switch p.Kind {
	case executor.TerminalReportComplete:
		return p.Result.Success && p.Result.WorkspaceResultRef == nil && bytes.Equal(p.ResultReference, []byte("null")) &&
			p.ResultAbsenceReason == executor.ProviderReportedResult &&
			(reported == "" || reported == executor.ProviderResultExplicitEmpty || reported == executor.ProviderResultOverSize)
	case executor.TerminalReportFail:
		return reported == "" && validPlacementText(p.Reason, 4096)
	case executor.TerminalReportEscalate:
		return reported == "" && validPlacementText(p.Event.TaskID, 512) && validPlacementText(p.Event.Reason, 4096)
	}
	return false
}

func validPlacementReceiptIdentity(p PlacementTerminalReceiptParams) bool {
	run := p.RunAdmission
	return coreplugin.ValidPlacementName(run.Placement) && validPlacementText(run.RunID, 512) && run.Validate() == nil &&
		!run.DispatchedAt.IsZero() && run.PredecessorRunID == "" && validPlacementText(p.AdmissionKey, 512) && validPlacementText(p.DedupNamespaceID, 512)
}

func samePlacementReceiptIdentity(p, expected PlacementTerminalReceiptParams) bool {
	return validPlacementReceiptIdentity(p) && p.AdmissionKey == expected.AdmissionKey && p.DedupNamespaceID == expected.DedupNamespaceID &&
		p.RunAdmission.RunID == expected.RunAdmission.RunID && p.RunAdmission.Placement == expected.RunAdmission.Placement &&
		p.RunAdmission.DispatchedAt.Equal(expected.RunAdmission.DispatchedAt) && p.RunAdmission.PredecessorRunID == expected.RunAdmission.PredecessorRunID
}
