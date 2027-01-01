package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// unavailablePolicy is explicitly absent: the lease binds no edge. The shared
// resolver alone decides the absent-binding default; no wire policy is invented.
func (r *RunnerRuntime) unavailablePolicy() string { return "" }

// handleUnavailableGate returns true only when policy permits the accept path.
func (r *RunnerRuntime) handleUnavailableGate(ctx context.Context, cause error, attempt int) (bool, error) {
	d, eligible, err := ResolveUnavailableDisposition(ctx, cause, r.unavailablePolicy())
	if err != nil {
		return false, err
	}

	record := r.gateEvaluationRecord(attempt)
	if eligible {
		record.MarkUnavailable(d, cause)
	} else {
		record.MarkError(cause)
	}
	if err := PersistGateEvaluation(ctx, r.taskSource, record, cause); err != nil {
		return false, err
	}
	if !eligible {
		var budget *GateRunBudgetError
		if errors.As(cause, &budget) {
			r.ensureFinalizer(ctx)
			r.transition(StateFailed)
			return false, r.finalizer.Finalize(ctx, Finalization{
				Payload:        TerminalPayload{Kind: TerminalReportFail, Reason: fmt.Sprintf("%s: %s", EscalationReasonGateError, cause)},
				AcceptedResult: budget.AcceptedResult(),
			})
		}
		reason := EscalationReasonGateError
		if coreplugin.IsPluginCrash(cause) {
			reason = "PLUGIN_CRASH"
		}
		return false, r.failGate(ctx, fmt.Sprintf("%s: %s", reason, cause))
	}
	switch d.PolicyAction {
	case "pass":
		return true, nil
	case "fail":
		return false, r.failGate(ctx, fmt.Sprintf("GATE_UNAVAILABLE: gate %q (%s), policy=fail: %s", record.GateName, d.Reason, cause))
	case "escalate":
		metadata := map[string]string{
			"reason": EscalationReasonGateUnavailable, "outcome": record.Outcome,
			"policy_action": d.PolicyAction, "unavailable_reason": d.Reason,
			"evaluation_id": record.EvaluationID, "gate_name": record.GateName,
			"from_state": record.FromState, "to_state": record.ToState,
			"unavailability_class": string(d.Class),
		}
		r.mu.RLock()
		workspace := r.workspace
		r.mu.RUnlock()
		if workspace != nil && workspace.RootDir != "" {
			metadata["worktree_path"] = workspace.RootDir
		}
		p := BuildEscalationPrompt(ctx, EscalationPromptInput{Source: GatePrompt, Reason: EscalationReasonGateUnavailable, Gate: record.GateName, Class: string(d.Class), Cause: d.Reason, Action: d.PolicyAction})
		return false, r.escalateForHumanReview(ctx, EscalationReasonGateUnavailable, p.Question, p.Options, p.Metadata(metadata, EscalationReasonGateUnavailable))
	default:
		return false, fmt.Errorf("invalid unavailable policy action %q", d.PolicyAction)
	}
}

// handleBlockedGate escalates a held refusal once and retains the checkpoint.
// A refusal observed now is an
// evaluated error outcome and is audited first; a block already held when the
// gate was about to dispatch evaluated nothing and writes no record.
func (r *RunnerRuntime) handleBlockedGate(ctx context.Context, blocked *GateInvocationBlockedError, attempt int) error {
	if blocked.Cause != nil {
		record := r.gateEvaluationRecord(attempt)
		record.MarkError(blocked)
		if err := PersistGateEvaluation(ctx, r.taskSource, record, blocked); err != nil {
			return err
		}
	}
	return r.escalate(ctx, EscalationReasonGateInvocationBlocked, GateInvocationEscalationQuestion(blocked), nil, GateInvocationEscalationMetadata(blocked), true)
}

func (r *RunnerRuntime) failGate(ctx context.Context, reason string) error {
	r.ensureFinalizer(ctx)
	r.transition(StateFailed)
	return r.finalizer.fail(ctx, reason, reason)
}

func (r *RunnerRuntime) gateEvaluationRecord(attempt int) GateEvaluationRecord {
	return GateEvaluationRecord{
		SchemaVersion: GateEvaluationSchemaVersion, Effort: r.flatEffort(), EvaluationID: uuid.NewString(), TaskID: r.lease.TaskID,
		Engine: r.lease.RequiredEngine, Model: r.lease.Contract.Model,
		FromState: string(StateGate), ToState: string(StateAccept),
		// RunGates exposes no structural attribution. This is one evaluation of the
		// bound set, not fabricated evaluations of gates the runner never attempted.
		GateName: strings.Join(r.lease.Contract.GateNames, ","), Attempt: attempt + 1,
	}
}

func (r *RunnerRuntime) flatEffort() string {
	l := r.lease
	if l.StageExecution != nil {
		return l.StageEffort()
	}
	if l.Contract.ExecutorDefaults != nil {
		if stage, err := ResolveExecution(l, nil); err == nil {
			return stage.Options["effort"]
		}
	}
	return l.Contract.ExecutorOptions["effort"]
}
