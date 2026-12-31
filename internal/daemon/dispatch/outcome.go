package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

// GateDiagnostic reports a continued, acknowledged gate skip in foreground output.
type GateDiagnostic struct {
	GateName      string `json:"gate_name"`
	FromState     string `json:"from_state"`
	ToState       string `json:"to_state"`
	Attempt       int    `json:"attempt"`
	Outcome       string `json:"outcome"`
	Passed        bool   `json:"passed"`
	EvaluatedPass bool   `json:"evaluated_pass"`
	PolicyAction  string `json:"policy_action"`
	Message       string `json:"message"`
	// Provider is the plugin id that served the gate (neutral serving identity,
	// not a model provider); explicit empty when no serving plugin is known.
	Provider string `json:"provider"`
}

// GateDiagnostics uses the current invocation's acknowledged audit records.
func (out DispatchOutcome) GateDiagnostics() []GateDiagnostic {
	if out.Observation == nil {
		return nil
	}
	var diagnostics []GateDiagnostic
	for _, receipt := range out.Observation.Events {
		if !receipt.Accepted || receipt.Event == nil || receipt.Event.Kind != "gate_evaluation" {
			continue
		}
		var record executor.GateEvaluationRecord
		if err := json.Unmarshal(receipt.Event.Payload, &record); err != nil {
			continue
		}
		if record.Outcome != executor.GateEvaluationOutcomeNotApplicable || record.PolicyAction != "continue" ||
			record.Passed || (record.EvaluatedPass != nil && *record.EvaluatedPass) ||
			strings.TrimSpace(record.GateName) == "" || strings.TrimSpace(record.GateReason) == "" {
			continue
		}
		diagnostics = append(diagnostics, GateDiagnostic{
			GateName: record.GateName, FromState: record.FromState, ToState: record.ToState, Attempt: record.Attempt,
			Outcome: record.Outcome, PolicyAction: record.PolicyAction, Message: record.GateReason, Provider: record.Provider,
		})
	}
	return diagnostics
}

// ClassifyOutcome is the one surface-neutral terminal taxonomy for a dispatch
// observation: the outcome token is the script contract, the code its mapping.
func ClassifyOutcome(out DispatchOutcome, err error) (string, int) {
	if out.Observation != nil && !out.Observation.Terminal.Confirmed && out.Observation.Terminal.Kind == executor.TerminalReportComplete && executor.TerminalReportWasUnsubmitted(out.Observation.Terminal.Err) {
		return "refused", 2
	}
	var terminal *executor.TerminalReportError
	if errors.As(err, &terminal) || (out.Observation != nil && out.Observation.Terminal.Attempted && !out.Observation.Terminal.Confirmed) {
		return "delivery_unconfirmed", 8
	}
	// A confirmed recovery escalation is handled; an unreported one needs recovery.
	var effect *executor.ExternalEffectRecoveryError
	confirmedEscalation := out.Observation != nil && out.Observation.Terminal.Confirmed && out.Observation.Terminal.Kind == executor.TerminalReportEscalate
	if errors.As(err, &effect) && !confirmedEscalation {
		return "recovery_required", 7
	}
	var state *executor.RunStateRecoveryError
	var audit *executor.GateEvaluationRecoveryError
	var result *executor.WorkspaceResultRecoveryError
	var binding *taskcoord.TaskBindingRecoveryError
	if errors.As(err, &state) || errors.As(err, &audit) || errors.As(err, &result) || errors.As(err, &binding) {
		return "recovery_required", 7
	}
	if out.Observation != nil && out.Observation.Terminal.Confirmed {
		if !settledDispatchError(err) {
			return "infrastructure_error", 2
		}
		switch out.Observation.Terminal.Kind {
		case executor.TerminalReportComplete:
			if err == nil && out.Result != nil && out.Result.ResultKind != executor.UncommittedSnapshotReason && out.Result.RepositoryLocator != "" && out.Result.RefName != "" && out.Result.HeadCommit != "" && out.Result.BaseCommit != "" {
				if out.RangeCompletion != nil {
					if !out.RangeCompletion.certified {
						return "recovery_required", 7
					}
					return "range_completed", 0
				}
				return "completed", 0
			}
		case executor.TerminalReportEscalate:
			return "escalated", 3
		case executor.TerminalReportFail:
			var handled *executor.HandledRunError
			if errors.As(err, &handled) && handled.Reason == executor.RunTimeoutReason {
				return "run_timeout", 5
			}
			if errors.As(err, &handled) && handled.Reason == executor.EnvironmentProblemCode {
				return "environment_problem", 5
			}
			if errors.As(err, &handled) && handled.Reason == executor.EngineRateLimited {
				return "engine_rate_limited", 5
			}
			if errors.As(err, &handled) && handled.Reason == executor.EngineUnauthenticated {
				return "engine_unauthenticated", 5
			}
			var timeout *executor.ExecutionTimeoutError
			if errors.As(err, &timeout) {
				return "execution_timeout", 5
			}
			if errors.As(err, &handled) && handled.Reason == executor.GateRunBudgetReason {
				return "failed", 5
			}
			if stateRefusal(out, err) != nil {
				return "refused", 2
			}
			// A final acknowledged fail-policy gate caused the failure. A rejection
			// from an earlier revision never changes a later accepted outcome.
			var last *executor.GateEvaluationRecord
			for _, r := range out.Observation.Events {
				if r.Event == nil || !r.Accepted {
					continue
				}
				if r.Event.Kind == "state_ack" {
					last = nil
				}
				if r.Event.Kind == "gate_evaluation" {
					var g executor.GateEvaluationRecord
					if json.Unmarshal(r.Event.Payload, &g) == nil {
						last = &g
					}
				}
			}
			if last != nil && last.PolicyAction == "fail" {
				return "gate_refused", 1
			}
			return "failed", 5
		}
		return "infrastructure_error", 2
	}
	var lost *executor.LeaseLostError
	if errors.As(err, &lost) {
		if lost != nil && lost.Loss.Reason == executor.LeaseLossCancelled && errors.Is(err, context.Canceled) {
			return "interrupted", 130
		}
		return "lease_lost", 6
	}
	if errors.Is(err, context.Canceled) {
		return "interrupted", 130
	}
	if err != nil && out.Observation == nil {
		return "refused", 2
	}
	return "infrastructure_error", 2
}

// State entry and ordinary progress share a reporting error. Match the
// rejection inside the failed state delivery, never a sibling in a joined error.
func stateRefusal(out DispatchOutcome, err error) *executor.ProgressReportError {
	if out.Placement != "adhoc" || out.TaskID == "" {
		return nil
	}
	var delivery *executor.SinkDeliveryError
	var report *executor.ProgressReportError
	if errors.As(err, &delivery) && delivery != nil && delivery.Kind == "state_ack" &&
		errors.As(delivery.Err, &report) && report != nil && report.Outcome == executor.ProgressReportRefused {
		return report
	}
	return nil
}

// Treat only the settled run's known classification and later cancellation/loss
// as compatible with confirmation. A joined cleanup error stays visible.
func settledDispatchError(err error) bool {
	if err == nil {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if !settledDispatchError(cause) {
				return false
			}
		}
		return true
	}
	switch err.(type) {
	case *executor.GateRunBudgetError, *executor.ExternalEffectViolationError, *executor.ExternalEffectCheckError, *executor.ExternalEffectRecoveryError, *executor.HandledRunError, *executor.ExecutionTimeoutError, *executor.ProgressReportError, *executor.LeaseLostError, *executor.EngineUnavailableError, *executor.ExecutorRequiredError:
		return true
	}
	if err == context.Canceled || err == context.DeadlineExceeded {
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return settledDispatchError(wrapped.Unwrap())
	}
	return false
}
