package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func dispatchDiagnosticLine(line string, result dispatch.DispatchOutcome, err error) string {
	if result.Placement != "" && result.Placement != "adhoc" {
		return line
	}
	d := dispatch.DiagnoseAdhoc(result, err)
	if d == nil && result.Recovery == nil {
		return line
	}
	return formatDispatchDiagnosticLine(line, d, result.Recovery, result.BindingSettlement)
}

func formatDispatchDiagnosticLine(line string, d *dispatch.AdhocDiagnostic, recovery *dispatch.AdhocRecovery, settlement *adhoclease.BindingSettlement) string {
	var suffix strings.Builder
	if d != nil {
		fmt.Fprintf(&suffix, " error_kind=%q cause=%q next_step=%q", d.ErrorKind, d.Cause, d.NextStep)
		if d.ReasonCode != "" {
			fmt.Fprintf(&suffix, " reason_code=%q", d.ReasonCode)
		}
		if d.Code != "" {
			fmt.Fprintf(&suffix, " code=%q", d.Code)
		}
		if d.Message != "" {
			fmt.Fprintf(&suffix, " message=%q", d.Message)
		}
		if len(d.Details) != 0 {
			if details, err := json.Marshal(d.Details); err == nil {
				fmt.Fprintf(&suffix, " details=%q", details)
			}
		}
	}
	if recovery != nil {
		if d == nil {
			fmt.Fprintf(&suffix, " recovery_next_step=%q", recovery.NextStep)
		}
		if recovery.BindingID != "" {
			fmt.Fprintf(&suffix, " binding_id=%q binding_recovery_command=%q", recovery.BindingID, recovery.BindingCommand)
		}
		if recovery.BindingScan != "" {
			fmt.Fprintf(&suffix, " binding_scan=%s", recovery.BindingScan)
		}
		if len(recovery.Workspaces) != 0 {
			raw, _ := json.Marshal(recovery.Workspaces)
			fmt.Fprintf(&suffix, " retained_workspaces=%q", raw)
		}
		if recovery.WorkspaceScan != "" {
			fmt.Fprintf(&suffix, " workspace_scan=%s", recovery.WorkspaceScan)
		}
	}
	if settlement != nil {
		fmt.Fprintf(&suffix, " binding_settlement=%q binding_settlement_operation_id=%q", settlement.Settlement, settlement.Receipt.OperationID)
	}
	return strings.TrimSuffix(line, "\n") + suffix.String() + "\n"
}

// dispatchRenderOptions carries CLI-only presentation state resolved from the
// serving plugin catalog, separate from the dispatch use case's outcome.
type dispatchRenderOptions struct {
	gateEvaluationsActionDeclared bool
}

func dispatchRenderOptionsFor(options []dispatchRenderOptions) dispatchRenderOptions {
	if len(options) == 0 {
		return dispatchRenderOptions{}
	}
	return options[0]
}

// renderDispatchAs is the one foreground renderer: it selects the final JSON
// object for --output-format json and the text line otherwise. Callers name it
// directly so the dispatch ingress guard can see the outcome reach it.
func renderDispatchAs(format string, out io.Writer, result dispatch.DispatchOutcome, err error, options ...dispatchRenderOptions) error {
	if format == "json" {
		return renderDispatchJSON(out, result, err, options...)
	}
	return renderDispatchOutcome(out, result, err, options...)
}

func poolAdmissionRefusalLine(output string, diagnostic *dispatch.AdhocDiagnostic) string {
	line := "dispatch refused"
	var outcome dispatch.EnqueueOutcome
	if json.Unmarshal([]byte(output), &outcome) == nil && outcome.RunID != "" {
		line += fmt.Sprintf(" run_id=%q admission_key=%q submission_outcome=%s", outcome.RunID, outcome.AdmissionKey, outcome.SubmissionOutcome)
		if outcome.Hint != "" {
			line += fmt.Sprintf(" hint=%q", outcome.Hint)
		}
	}
	return strings.TrimSuffix(formatDispatchDiagnosticLine(line, diagnostic, nil, nil), "\n")
}

func dispatchDisputeDiagnostics(result dispatch.DispatchOutcome) []executor.GateDisputeDiagnostic {
	var diagnostics []executor.GateDisputeDiagnostic
	if result.Observation != nil {
		for _, receipt := range result.Observation.Events {
			if !receipt.Accepted || receipt.Event == nil || receipt.Event.Kind != "gate_evaluation" {
				continue
			}
			var record executor.GateEvaluationRecord
			if json.Unmarshal(receipt.Event.Payload, &record) == nil && record.DisputeDiagnostic != nil {
				diagnostics = append(diagnostics, *record.DisputeDiagnostic)
			}
		}
	}
	return diagnostics
}

func renderDispatchJSON(out io.Writer, result dispatch.DispatchOutcome, err error, options ...dispatchRenderOptions) error {
	opts := dispatchRenderOptionsFor(options)
	status, code := classifyDispatch(result, err)
	resultRef := result.Result
	if resultRef != nil {
		if head := retainedResultHead(result, status); head != resultRef.HeadCommit {
			copied := *resultRef
			copied.HeadCommit = head
			resultRef = &copied
		}
	}
	view := result.TerminalView(status, code, err)
	code = view.Code
	if publishErr := result.PublishTerminal(view); publishErr != nil {
		return outcomePublicationError(publishErr, err)
	}
	observation := struct {
		dispatch.ClaimReport
		DetachedWarning *dispatch.DetachedWarning `json:"detached_process_warning,omitempty"`
		dispatch.EnqueueResult
		Outcome           string                        `json:"outcome"`
		ExitCode          int                           `json:"exit_code"`
		Placement         string                        `json:"placement"`
		RunID             string                        `json:"run_id,omitempty"`
		AdmissionKey      string                        `json:"admission_key,omitempty"`
		DispatchedAt      time.Time                     `json:"dispatched_at,omitzero"`
		ProviderTerminal  string                        `json:"provider_terminal"`
		ReportKind        executor.TerminalReportKind   `json:"report_kind"`
		CodeReviewStatus  string                        `json:"code_review_status,omitempty"`
		Gates             []dispatchGateRosterEntry     `json:"gates,omitempty"`
		GateRosterSource  string                        `json:"gate_roster_source,omitempty"`
		Result            *dispatch.ResultReference     `json:"result_reference,omitempty"`
		SnapshotStatus    executor.SnapshotStatus       `json:"snapshot_status,omitempty"`
		SnapshotDeadline  bool                          `json:"snapshot_deadline_exceeded,omitempty"`
		Range             *dispatch.RangeCompletion     `json:"range_completion,omitempty"`
		ArtifactRecovery  *executor.ArtifactRecovery    `json:"artifact_recovery,omitempty"`
		Recovery          *dispatch.AdhocRecovery       `json:"recovery,omitempty"`
		BindingSettlement *adhoclease.BindingSettlement `json:"binding_settlement,omitempty"`
		// GateEvaluations projects the frozen gate audits so a JSON consumer
		// reads each gate's serving provider, not only the live text.
		GateEvaluations    []gateEvaluationJSON             `json:"gate_evaluations,omitempty"`
		GateDiagnostics    []dispatch.GateDiagnostic        `json:"gate_diagnostics,omitempty"`
		DisputeDiagnostics []executor.GateDisputeDiagnostic `json:"dispute_diagnostics,omitempty"`

		GateEvaluationsCommand string `json:"gate_evaluations_command,omitempty"`

		LeaseBranchDisposition *executor.LeaseBranchDisposition `json:"lease_branch_disposition,omitempty"`
		EngineProvenance       *executor.EngineProvenance       `json:"engine_provenance,omitempty"`
		RunTimeout             *dispatch.AdhocRunTimeout        `json:"run_timeout,omitempty"`
		StageProvenance        []executor.StageEngineProvenance `json:"stage_provenance,omitempty"`
		*dispatch.AdhocDiagnostic
	}{
		ClaimReport: result.ClaimReport, DetachedWarning: result.DetachedWarning,
		EnqueueResult: view.EnqueueResult, Outcome: status, ExitCode: code, Placement: "adhoc", RunID: result.RunID,
		AdmissionKey: result.AdmissionKey, DispatchedAt: result.DispatchedAt,
		ProviderTerminal: view.Provider, ReportKind: view.Kind, CodeReviewStatus: view.CodeReviewStatus, Result: resultRef, Range: result.RangeCompletion,
		Gates: dispatchGateRoster(result.Observation), GateRosterSource: dispatchGateRosterSource(result.Observation),
		SnapshotStatus: result.SnapshotStatus, SnapshotDeadline: result.SnapshotDeadline,
		LeaseBranchDisposition: result.LeaseBranchDisposition,
		ArtifactRecovery:       result.ArtifactRecovery, Recovery: result.Recovery,
		BindingSettlement:      result.BindingSettlement,
		EngineProvenance:       result.EngineProvenance,
		RunTimeout:             result.RunTimeout,
		GateDiagnostics:        result.GateDiagnostics(),
		DisputeDiagnostics:     dispatchDisputeDiagnostics(result),
		GateEvaluationsCommand: gateEvaluationsCommand(result.TaskID, opts.gateEvaluationsActionDeclared),
		AdhocDiagnostic:        view.Diagnostic,
	}
	if result.Observation != nil {
		observation.GateEvaluations = gateEvaluationProjection(result.Observation.Events)
		observation.StageProvenance = result.Observation.StageProvenance
	}
	raw, writeErr := json.Marshal(observation)
	if writeErr == nil {
		writeErr = dispatchWriteText(out, string(raw)+"\n")
	}
	if writeErr != nil {
		if code != 8 && code != 130 {
			status, code = "infrastructure_error", 2
		}
		err = fmt.Errorf("foreground output incomplete: outcome=%s exit_code=%d: %w", status, code, errors.Join(err, writeErr))
	}
	if code == 0 {
		return nil
	}
	return &DispatchExitError{Outcome: status, Code: code, Cause: err}
}

// gateEvaluationJSON is the host projection of a gate-evaluation audit for the
// CLI JSON outcome and run inspect. The shared record omits an empty provider to
// keep the scheduler and worker wire encodings unchanged; this host shape always
// emits the field, explicit empty included. The fields mirror the record exactly
// apart from that provider tag.
type gateEvaluationJSON struct {
	ErrorClass          string                   `json:"error_class,omitempty"`
	UnavailabilityClass gate.UnavailabilityClass `json:"unavailability_class,omitempty"`
	SchemaVersion       int                      `json:"schema_version"`
	EvaluationID        string                   `json:"evaluation_id"`
	FromState           string                   `json:"from_state"`
	ToState             string                   `json:"to_state"`
	Outcome             string                   `json:"outcome"`
	PolicyAction        string                   `json:"policy_action"`
	GateReason          string                   `json:"gate_reason,omitempty"`
	UnavailableReason   string                   `json:"unavailable_reason"`
	Diagnostic          string                   `json:"diagnostic"`
	TaskID              string                   `json:"task_id"`
	Engine              string                   `json:"engine"`
	Model               string                   `json:"model"`
	Effort              string                   `json:"effort,omitempty"`
	Provider            string                   `json:"provider"`
	GateName            string                   `json:"gate_name"`
	Attempt             int                      `json:"attempt"`
	Passed              bool                     `json:"passed"`
	EvaluatedPass       *bool                    `json:"evaluated_pass,omitempty"`
	Violations          []gate.Violation         `json:"violations"`
	NotApplicableGates  []string                 `json:"not_applicable_gates,omitempty"`
	StartedAt           string                   `json:"started_at,omitempty"`
	FinishedAt          string                   `json:"finished_at,omitempty"`
}

func newGateEvaluationJSON(record executor.GateEvaluationRecord) gateEvaluationJSON {
	return gateEvaluationJSON{
		ErrorClass: record.ErrorClass, UnavailabilityClass: record.UnavailabilityClass,
		SchemaVersion: record.SchemaVersion, EvaluationID: record.EvaluationID,
		FromState: record.FromState, ToState: record.ToState, Outcome: record.Outcome,
		PolicyAction: record.PolicyAction, GateReason: record.GateReason,
		UnavailableReason: record.UnavailableReason, Diagnostic: record.Diagnostic,
		TaskID: record.TaskID, Engine: record.Engine, Model: record.Model, Effort: record.Effort,
		Provider: record.Provider, GateName: record.GateName, Attempt: record.Attempt,
		Passed: record.Passed, EvaluatedPass: record.EvaluatedPass,
		Violations: record.Violations, NotApplicableGates: record.NotApplicableGates,
	}
}

// gateEvaluationProjection decodes the frozen gate audits in event order for the
// JSON outcome. A malformed event is skipped, never fabricated; the text path
// already refuses to render it.
func gateEvaluationProjection(events []executor.EventReceipt) []gateEvaluationJSON {
	var records []gateEvaluationJSON
	for _, receipt := range events {
		if receipt.Event == nil || receipt.Event.Kind != "gate_evaluation" {
			continue
		}
		var record executor.GateEvaluationRecord
		if json.Unmarshal(receipt.Event.Payload, &record) != nil {
			continue
		}
		records = append(records, newGateEvaluationJSON(record))
	}
	return records
}

// projectGateEvaluations wraps inspected host records in the host JSON shape.
func projectGateEvaluations(records []executor.GateEvaluationRecord) []gateEvaluationJSON {
	if len(records) == 0 {
		return nil
	}
	out := make([]gateEvaluationJSON, 0, len(records))
	for _, record := range records {
		out = append(out, newGateEvaluationJSON(record))
	}
	return out
}
