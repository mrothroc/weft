package mcp

import (
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// AdhocDispatchResult is the MCP observation of a single-shot invocation. It
// carries correlation and retained result evidence, never authority tokens.
// Error strings are diagnostic; receipts remain the terminal-report facts.
type AdhocDispatchResult struct {
	DetachedWarning   *dispatch.DetachedWarning        `json:"detached_process_warning,omitempty"`
	Placement         string                           `json:"placement"`
	AdmissionKey      string                           `json:"admission_key"`
	RunID             string                           `json:"run_id"`
	DispatchedAt      time.Time                        `json:"dispatched_at"`
	Status            string                           `json:"status"`
	ExitCode          int                              `json:"exit_code"`
	Observation       *AdhocRunObservation             `json:"observation,omitempty"`
	EngineProvenance  *executor.EngineProvenance       `json:"engine_provenance,omitempty"`
	RunTimeout        *dispatch.AdhocRunTimeout        `json:"run_timeout,omitempty"`
	StageProvenance   []executor.StageEngineProvenance `json:"stage_provenance,omitempty"`
	Result            *dispatch.ResultReference        `json:"result_reference,omitempty"`
	SnapshotStatus    executor.SnapshotStatus          `json:"snapshot_status,omitempty"`
	SnapshotDeadline  bool                             `json:"snapshot_deadline_exceeded,omitempty"`
	Error             string                           `json:"error,omitempty"`
	Recovery          *dispatch.AdhocRecovery          `json:"recovery,omitempty"`
	BindingSettlement *adhoclease.BindingSettlement    `json:"binding_settlement,omitempty"`
	*dispatch.AdhocDiagnostic
}

// AdhocRunObservation projects the seam's frozen observation to decodable JSON.
type AdhocRunObservation struct {
	RunID        string                  `json:"run_id"`
	Attempt      uint64                  `json:"attempt"`
	Mode         string                  `json:"mode"`
	GateNames    []string                `json:"gate_names"`
	RunStartedAt time.Time               `json:"run_started_at"`
	Terminal     AdhocTerminalReceipt    `json:"terminal"`
	Events       []executor.EventReceipt `json:"events"`
	Failures     []string                `json:"failures,omitempty"`
}

// AdhocTerminalReceipt records one terminal delivery, not a second report.
type AdhocTerminalReceipt struct {
	Kind      executor.TerminalReportKind `json:"kind"`
	Attempted bool                        `json:"attempted"`
	Confirmed bool                        `json:"confirmed"`
	Error     string                      `json:"error,omitempty"`
}

func adhocDispatchResult(out dispatch.DispatchOutcome, err error) AdhocDispatchResult {
	status, exitCode := dispatch.ClassifyOutcome(out, err)
	result := AdhocDispatchResult{DetachedWarning: out.DetachedWarning, Placement: out.Placement, AdmissionKey: out.AdmissionKey, RunID: out.RunID, DispatchedAt: out.DispatchedAt, Result: out.Result, SnapshotStatus: out.SnapshotStatus, SnapshotDeadline: out.SnapshotDeadline, Status: status, ExitCode: exitCode, Recovery: out.Recovery, BindingSettlement: out.BindingSettlement, EngineProvenance: out.EngineProvenance, RunTimeout: out.RunTimeout, AdhocDiagnostic: dispatch.DiagnoseAdhoc(out, err)}
	if err != nil {
		result.Error = err.Error()
	}
	if out.Observation != nil {
		result.Observation = adhocRunObservation(*out.Observation)
		result.StageProvenance = out.Observation.StageProvenance
	}
	return result
}
func adhocRunObservation(o worker.RunObservation) *AdhocRunObservation {
	result := &AdhocRunObservation{RunID: o.RunID, Attempt: o.Attempt, Mode: o.Mode, GateNames: o.GateNames, RunStartedAt: o.RunStartedAt, Events: o.Events, Terminal: AdhocTerminalReceipt{Kind: o.Terminal.Kind, Attempted: o.Terminal.Attempted, Confirmed: o.Terminal.Confirmed}}
	if o.Terminal.Err != nil {
		result.Terminal.Error = o.Terminal.Err.Error()
	}
	for _, failure := range o.Failures {
		if failure != nil {
			result.Failures = append(result.Failures, failure.Error())
		}
	}
	return result
}

func renderAdhocDispatchOutcome(result dispatch.DispatchOutcome, err error) (*gomcp.CallToolResult, error) {
	response := adhocDispatchResult(result, err)
	rendered, renderErr := JsonResult(response)
	if renderErr == nil {
		rendered.IsError = err != nil || response.Status != "completed"
	}
	return rendered, renderErr
}
