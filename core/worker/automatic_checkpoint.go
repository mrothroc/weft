package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// A waiver and a rejection both consume a position without adding a passed
// gate. Keep the audited prefix independently of completion evidence.
const automaticCheckpointVersion = 3

type automaticProgress struct {
	Policies []string           `json:"policies"`
	Prefix   []automaticOutcome `json:"prefix"`
	Hold     bool               `json:"hold,omitempty"`
}

type automaticOutcome struct {
	Gate       string                   `json:"gate"`
	Evaluation string                   `json:"evaluation"`
	Outcome    string                   `json:"outcome"`
	Count      int                      `json:"count"`
	Class      gate.UnavailabilityClass `json:"class,omitempty"`
	Reason     string                   `json:"reason,omitempty"`
	Invocation string                   `json:"invocation,omitempty"`
}

func (a *automaticProgress) appendOutcome(r executor.GateEvaluationRecord, result *gate.RunResult, passed []gate.GateResult, invocationID string) []gate.GateResult {
	item := automaticOutcome{Gate: r.GateName, Evaluation: r.EvaluationID, Outcome: r.Outcome, Class: r.UnavailabilityClass, Reason: r.UnavailableReason}
	if result == nil {
		// Transport errors leave the invocation pending in the ledger.
		item.Invocation = invocationID
	} else if result.Accepted {
		item.Count = len(result.Results)
		passed = append(passed, result.Results...)
	}
	a.Prefix = append(a.Prefix, item)
	return passed
}

func (a *automaticProgress) rejected() bool {
	return a != nil && slices.ContainsFunc(a.Prefix, func(o automaticOutcome) bool { return o.Outcome == executor.GateEvaluationOutcomeRejected })
}

func (a *automaticProgress) valid(cp *executor.GateCheckpoint) bool {
	n := len(cp.GateNames)
	if a == nil || a.Prefix == nil || a.Hold || n < 2 || len(a.Policies) != n || len(a.Prefix) > n {
		return false
	}
	for _, policy := range a.Policies {
		if policy == "" {
			return false
		}
		if _, err := gate.ResolveUnavailablePolicy(policy, gate.UnavailabilityUnavailable); err != nil {
			return false
		}
	}
	remaining := cp.PassedGates
	seen := map[string]bool{}
	for i, v := range a.Prefix {
		if v.Gate != cp.GateNames[i] || v.Evaluation == "" || seen[v.Evaluation] || v.Count < 0 || v.Count > len(remaining) {
			return false
		}
		seen[v.Evaluation] = true
		if v.Outcome == executor.GateEvaluationOutcomeUnavailable {
			action, err := gate.ResolveUnavailablePolicy(a.Policies[i], v.Class)
			if err != nil || action != "pass" || v.Reason == "" || v.Count != 0 || (v.Class != gate.UnavailabilityUnavailable && v.Class != gate.UnavailabilityUnresolved) {
				return false
			}
			continue
		}
		if v.Class != "" || v.Reason != "" || v.Invocation != "" {
			return false
		}
		switch v.Outcome {
		case executor.GateEvaluationOutcomeRejected:
			if v.Count != 0 {
				return false
			}
		case executor.GateEvaluationOutcomePassed, executor.GateEvaluationOutcomeNotApplicable:
			for _, gr := range remaining[:v.Count] {
				if gr.GateName != v.Gate || !gr.PermitsAdvance() {
					return false
				}
			}
			remaining = remaining[v.Count:]
		default:
			return false
		}
	}
	return len(remaining) == 0
}

func (r restoredCompletion) pendingMatches(cp *executor.GateCheckpoint, inv executor.GateInvocation) bool {
	next := len(cp.PassedGates)
	if a := r.auto; a != nil {
		next = len(a.Prefix)
		for _, o := range a.Prefix {
			if o.Outcome == executor.GateEvaluationOutcomeUnavailable && o.Gate == inv.GateName && o.Invocation == inv.InvocationID {
				return true
			}
		}
	}
	return next < len(cp.GateNames) && cp.GateNames[next] == inv.GateName
}

// Preserve the original input (including raw artifact numbers and pre-rebase
// root) across a second interruption during replay.
func (r restoredCompletion) updateProgress(cp *executor.GateCheckpoint) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(cp.StageOutput, &fields); err != nil {
		return err
	}
	var evidence completionCheckpoint
	if err := json.Unmarshal(fields["completion_evidence"], &evidence); err != nil {
		return err
	}
	evidence.Auto = r.auto
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	fields["completion_evidence"] = raw
	cp.StageOutput, err = json.Marshal(fields)
	return err
}

// Replay audits the remaining occurrences under their saved availability
// policies. Gate-only recovery has no engine with which to attempt a revision.
func (w *WorkerLoop) recordResumedAutomatic(ctx context.Context, cp *executor.GateCheckpoint, restored restoredCompletion, gn string, result *gate.RunResult, err error, completedGateResults []gate.GateResult, invocations *executor.GateInvocationLedger) ([]gate.GateResult, error) {
	a := restored.auto
	b := restored.sequence[gn]
	record := evaluationRecord(&executor.TaskLease{TaskID: cp.TaskID, RequiredEngine: cp.RequiredEngine, Contract: executor.TaskContract{Model: cp.Model}}, b.From, b.To, gn, cp.RetryCount)
	record.Effort = restored.effort
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		d, eligible, policyErr := executor.ResolveUnavailableDisposition(ctx, err, a.Policies[len(a.Prefix)])
		if policyErr != nil {
			return nil, policyErr
		}
		if eligible {
			record.MarkUnavailable(d, err)
		} else {
			record.MarkError(err)
		}
		result = nil
	} else {
		record.ApplyVerdict(result)
	}
	if e := executor.PersistGateEvaluation(ctx, w.reporter, record, err); e != nil {
		return nil, &executor.RunStateRecoveryError{Err: e}
	}
	a.Hold = err != nil && record.PolicyAction != "pass"
	if !a.Hold {
		inv, _ := executor.GateInvocationFromContext(ctx, gn)
		completedGateResults = a.appendOutcome(record, result, completedGateResults, inv.InvocationID)
	}
	if e := restored.updateProgress(cp); e != nil {
		return nil, &executor.RunStateRecoveryError{Err: e}
	}
	if !w.saveResumeProgress(ctx, cp, completedGateResults, invocations) {
		return nil, &executor.RunStateRecoveryError{Err: errors.New("cannot save resumed automatic progress")}
	}
	if a.Hold {
		if record.PolicyAction == "escalate" {
			if e := w.reportGateStop(ctx, cp, executor.EscalationPromptInput{Reason: executor.EscalationReasonGateUnavailable, Gate: gn, Class: string(record.UnavailabilityClass), Cause: record.UnavailableReason, Action: record.PolicyAction}); e != nil {
				return nil, e
			}
			return nil, &executor.HandledRunError{Reason: "GATE_UNAVAILABLE"}
		}
		return nil, err
	}
	return completedGateResults, nil
}

// Some stores persist stage output but have no separate guard column.
// Check the embedded hold before expiry or workspace reconciliation.
func automaticCheckpointHeld(cp *executor.GateCheckpoint) bool {
	var saved struct {
		Evidence struct {
			Version int `json:"version"`
			Auto    struct {
				Hold bool `json:"hold"`
			} `json:"automatic"`
		} `json:"completion_evidence"`
	}
	return json.Unmarshal(cp.StageOutput, &saved) == nil && saved.Evidence.Version == automaticCheckpointVersion && saved.Evidence.Auto.Hold
}
