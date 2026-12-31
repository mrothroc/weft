package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

// recoveryError prevents cleanup when durable delivery has not completed. It has
// an explicit pointer-receiver Error method so that wrapping a *recoveryError
// with fmt.Errorf %w stays vet-clean and errors.As can still classify it.
type recoveryError struct{ cause error }

func (e *recoveryError) Error() string { return e.cause.Error() }
func (e *recoveryError) Unwrap() error { return e.cause }

// IsWorkflowRecovery reports whether err carries a workflow-recovery cause.
// Recovery means durable delivery did not complete, so the run must stay paused
// for inspection rather than be cleaned up or reported through a caller's
// generic Fail fallback. It recognizes wrapped causes; nil, a plain error and a
// handled or terminal report are not recovery.
func IsWorkflowRecovery(err error) bool {
	var recovery *recoveryError
	return errors.As(err, &recovery)
}

func (w *WorkflowRunner) recordEvaluation(ctx context.Context, record executor.GateEvaluationRecord, cause error) error {
	w.dispute.audit(&record)
	evaluatedPass := record.EvaluatedPass != nil && *record.EvaluatedPass
	if err := executor.PersistGateEvaluation(ctx, w.reporter, record, cause); err != nil {
		return err
	}
	w.lastEvaluation = record
	if w.dispute.auditDone {
		w.dispute.guardAcknowledged = true
	}
	if record.Outcome == executor.GateEvaluationOutcomeRejected {
		w.lastRejectedGate = record
		w.lastRejectedRoute = observedGateRoute(ctx, record.GateName)
	}
	if w.completion != nil {
		w.completion.gateEvaluations++
		w.completion.evaluatedPass = w.completion.evaluatedPass || evaluatedPass
		if record.Outcome == executor.GateEvaluationOutcomeUnavailable {
			w.completion.unavailableGates = append(w.completion.unavailableGates, executor.UnavailableGateSummary{
				GateName: record.GateName, FromState: record.FromState, ToState: record.ToState,
				Attempt: record.Attempt, UnavailabilityClass: record.UnavailabilityClass,
				UnavailableReason: record.UnavailableReason, PolicyAction: record.PolicyAction,
			})
		}
	}
	return nil
}

func evaluationRecord(lease *executor.TaskLease, from, to, name string, attempt int) executor.GateEvaluationRecord {
	return executor.GateEvaluationRecord{
		SchemaVersion: executor.GateEvaluationSchemaVersion, Effort: lease.StageEffort(), EvaluationID: uuid.NewString(), TaskID: lease.TaskID,
		Engine: lease.RequiredEngine, Model: lease.Contract.Model,
		FromState: from, ToState: to, GateName: name, Attempt: attempt + 1, PolicyAction: "none",
	}
}

func (w *WorkflowRunner) handleUnavailable(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, def *process.ProcessDefinition, workState, from, to, name string, attempt int, cause error) (gateSequenceResult, error) {
	return w.handleUnavailableWithStop(ctx, lease, workspace, def, workState, from, to, name, attempt, cause, nil)
}

func (w *WorkflowRunner) handleUnavailableWithStop(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, def *process.ProcessDefinition, workState, from, to, name string, attempt int, cause error, beforeStop func() error) (gateSequenceResult, error) {
	binding := process.GateBinding{}
	for _, b := range def.GateBindings {
		if b.From == from && b.To == to && b.Gate == name {
			binding = b
			break
		}
	}
	d, eligible, err := executor.ResolveUnavailableDisposition(ctx, cause, binding.UnavailablePolicy())
	if err != nil {
		return gateSequenceResult{}, err
	}
	if !eligible {
		return gateSequenceResult{}, cause
	}
	if w.dispute.targets(from, to, name) || (len(w.dispute.request.Disputes) != 0 && d.PolicyAction != "pass") {
		d.PolicyAction = "escalate"
	}
	class, reason, policy := d.Class, d.Reason, d.PolicyAction
	record := evaluationRecord(lease, from, to, name, attempt)
	record.MarkUnavailable(d, cause)
	if err := w.recordEvaluation(ctx, record, cause); err != nil {
		return gateSequenceResult{}, err
	}
	slog.Warn("unavailable gate policy applied; no gate verdict was obtained",
		"gate_name", name, "from_state", from, "to_state", to, "attempt", record.Attempt,
		"unavailability_class", class, "unavailable_reason", reason, "policy_action", policy)
	if policy != "pass" && beforeStop != nil {
		if err := beforeStop(); err != nil {
			return gateSequenceResult{}, err
		}
	}
	switch policy {
	case "pass":
		return gateSequenceResult{allPassed: true}, nil
	case "fail":
		return gateSequenceResult{}, fmt.Errorf("GATE_UNAVAILABLE gate %q unavailability_class=%s unavailable_reason=%s policy_action=fail: %w", name, class, reason, cause)
	case "escalate":
	default:
		return gateSequenceResult{}, fmt.Errorf("invalid unavailable policy %q", policy)
	}
	state, handler := findEscalationState(def, from, workState, to)
	if state == "" {
		state = from
	}
	metadata := buildStateEscalationMetadata(state, handler, workspace)
	for k, v := range map[string]string{
		"reason": "GATE_UNAVAILABLE", "outcome": "unavailable", "policy_action": policy,
		"unavailable_reason": reason, "evaluation_id": record.EvaluationID, "gate_name": name,
		"from_state": from, "to_state": to, "unavailability_class": string(class),
	} {
		metadata[k] = v
	}
	if len(w.dispute.request.Disputes) != 0 {
		ids := make([]string, 0, len(w.dispute.request.Disputes))
		for _, item := range w.dispute.request.Disputes {
			ids = append(ids, item.FindingRef)
		}
		metadata["dispute_ids"] = strings.Join(ids, ",")
		metadata["evaluation_id"] = w.dispute.source.EvaluationID
		metadata["gate_name"] = w.dispute.source.GateName
		if w.dispute.reviewedHead != "" {
			metadata["reviewed_head"] = w.dispute.reviewedHead
		} else if record.ReviewedHead != "" {
			metadata["reviewed_head"] = record.ReviewedHead
		}
	}
	const code = executor.EscalationReasonGateUnavailable
	p := executor.BuildEscalationPrompt(ctx, executor.EscalationPromptInput{Source: executor.GatePrompt, Reason: code, Gate: name, Class: string(class), Cause: reason, Action: policy})
	event, err := w.buildHumanReviewEvent(ctx, lease, workspace, state, handler, code, p.Question, p.Options, p.Metadata(metadata, code))
	if err != nil {
		return gateSequenceResult{}, err
	}
	classification := "workflow escalated"
	if workState == "" {
		classification = "gate unavailable"
	}
	if err := w.submitHumanReviewEvent(ctx, event, classification); err != nil {
		return gateSequenceResult{}, &recoveryError{fmt.Errorf("deliver unavailable escalation: %w", err)}
	}
	return gateSequenceResult{terminal: true, preserveWorkspace: true}, nil
}
