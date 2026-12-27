package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

type automaticRejection struct {
	source      executor.GateEvaluationRecord
	route       gateDisputeRoute
	annotations []any
}

// automaticEdge defers state changes until all ordinary verdicts are known.
func (w *WorkflowRunner) automaticEdge(ctx context.Context, lease *executor.TaskLease, ws *executor.Workspace, def *process.ProcessDefinition, work map[string]bool, from, to string) (string, error) {
	indexes := bindingOccurrences(def, from, to, true)
	if len(indexes) == 0 {
		return to, nil
	}
	plan, err := w.observeGateEdge(ctx, def, lease, from, indexes, namesForBindings(def, indexes))
	if err != nil {
		return "", err
	}
	input, err := w.captureWorkflowGateInput(ctx, lease, ws)
	if err != nil {
		return "", err
	}
	if w.rangePlan == nil && len(indexes) > 1 {
		plan.auto = &automaticProgress{Prefix: make([]automaticOutcome, 0, len(indexes))}
		for _, idx := range indexes {
			b := def.GateBindings[idx]
			plan.auto.Policies = append(plan.auto.Policies, b.UnavailablePolicy())
			if w.dispute.targets(from, to, b.Gate) {
				w.dispute.targetAhead = true
				w.dispute.ensureGuard()
			}
		}
	}
	var rejected []automaticRejection
	var passed []gate.GateResult
	for pos, b := range plan.bindings {
		// Range runs retain their per-dispatch checkpoint contract.
		dispatchPlan := plan
		if w.rangePlan != nil {
			dispatchPlan = &gateSequencePlan{state: from, bindings: plan.bindings[pos : pos+1]}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if pos > 0 {
			if err := w.validateGateContextObservations(ctx); err != nil {
				return "", err
			}
		}
		if w.dispute.targets(from, to, b.Gate) {
			w.dispute.targetAhead = false
		}
		gateStarted := time.Now().UTC()
		route := observeGateRoute(ctx, b.Gate)
		gc := w.dispute.gateContext(route, from, to, b.Gate)
		out := gate.StageOutput{Data: input.forBinding(b)}
		result, invocationID, evalErr := w.dispatchGate(gc, lease, ws, from, b.Gate, out, passed, 0, dispatchPlan)
		executor.RecordGateStepTiming(ctx, b.Gate, from, to, 1, gateStarted, time.Now().UTC())
		if executor.RunDeadlineExceeded(ctx) {
			return "", errors.Join(context.DeadlineExceeded, evalErr)
		}
		var blocked *executor.GateInvocationBlockedError
		if errors.As(evalErr, &blocked) {
			return "", w.handleBlockedGate(ctx, lease, ws, from, from, to, 0, blocked)
		}
		if evalErr != nil {
			// An unconfirmed terminal report must not turn an audited
			// error into an unevaluated sibling at startup.
			hold := func() error {
				if plan.auto == nil || w.checkpointStore == nil {
					return nil
				}
				plan.auto.Hold = true
				if !w.saveWorkflowCheckpoint(ctx, lease, ws, passed, out, 0, plan) {
					return &executor.RunStateRecoveryError{Err: errors.New("cannot retain terminal automatic disposition")}
				}
				return nil
			}

			if gate.ClassifyEvaluationError(ctx, evalErr) == "" {
				if err := w.recordWorkflowGateError(ctx, lease, from, to, b.Gate, 0, evalErr); err != nil {
					return "", err
				}
				if err := hold(); err != nil {
					return "", err
				}
				if w.dispute.requiresEscalation() {
					return "", w.escalateDispute(ctx, lease, ws, def, from, "", to)
				}
				return "", fmt.Errorf("auto gate %q at %q->%q: %w", b.Gate, from, to, evalErr)
			}
			d, err := w.handleUnavailableWithStop(ctx, lease, ws, def, "", from, to, b.Gate, 0, evalErr, hold)
			if err != nil {
				return "", err
			}
			if d.terminal {
				return "", &executor.HandledRunError{Reason: "gate unavailable"}
			}
			result = nil
		} else {
			if err := w.recordWorkflowGateEvaluation(route, lease, from, to, b.Gate, 0, result, input.WorkspaceSnapshot); err != nil {
				return "", err
			}
			if w.dispute.requiresEscalation() {
				w.persistDisputeGuardClear(ctx, lease, ws, passed, out, 0, dispatchPlan)
				return "", w.escalateDispute(ctx, lease, ws, def, from, "", to)
			}
			if !result.Accepted {
				rejected = append(rejected, automaticRejection{w.lastRejectedGate, w.lastRejectedRoute, slices.Clone(result.Annotations)})
			}
		}
		if plan.auto != nil {
			passed = plan.auto.appendOutcome(w.lastEvaluation, result, passed, invocationID)
			if w.checkpointStore != nil && !w.saveWorkflowCheckpoint(ctx, lease, ws, passed, out, 0, plan) {
				return "", &executor.RunStateRecoveryError{Err: errors.New("cannot save automatic gate progress")}
			}
		} else {
			w.persistDisputeGuardClear(ctx, lease, ws, nil, out, 0, dispatchPlan)
			if result != nil && result.Accepted {
				if candidate := validatedNoChangeCandidate(input, result.Results); candidate != nil {
					w.completion.noChangeCandidate = candidate
				}
			}
		}
		if w.dispute.resolved {
			w.dispute.resolve()
		}
		if len(rejected) > 0 && w.rangePlan != nil {
			break
		}
	}
	if len(rejected) == 0 {
		if candidate := validatedNoChangeCandidate(input, passed); candidate != nil {
			w.completion.noChangeCandidate = candidate
		}
		return to, nil
	}
	return w.rewindAutomatic(ctx, lease, ws, def, work, from, to, rejected)
}

// Partition by gate before selecting one source for revision and disputes.
// A later human finding takes precedence over an earlier fixable one.
func (w *WorkflowRunner) rewindAutomatic(ctx context.Context, lease *executor.TaskLease, ws *executor.Workspace, def *process.ProcessDefinition, work map[string]bool, from, to string, rejected []automaticRejection) (string, error) {
	w.completion.noChangeCandidate = nil
	prev := selectWorkflowPredecessor(def, work, w.rangePlan, from)
	if err := w.checkRangeEntry(ctx, lease, ws, def, from, prev); err != nil {
		return "", err
	}
	if prev == "" {
		return "", fmt.Errorf("auto gate %q rejected at %q->%q but no previous work state found", rejected[0].source.GateName, from, to)
	}
	policy := w.retryPolicy()
	primary := 0
	for i, r := range rejected {
		auto, aa, human, ha := policy.Partition(r.source.GateName, r.source.Violations, r.annotations)
		if len(human) > 0 {
			_, err := w.escalateGateViolations(ctx, lease, ws, def, prev, from, to, r.source.GateName, policy, auto, aa, human, ha)
			if err != nil {
				return "", err
			}
			return "", &executor.HandledRunError{Reason: "workflow escalated"}
		}
		if len(rejected[primary].source.Violations) == 0 && len(r.source.Violations) > 0 {
			primary = i
		}
	}
	selected := rejected[primary]
	src := selected.source
	if !w.revisionBudget.CanRerun() {
		return "", w.handleBudgetExhaustion(ctx, lease, ws, def, prev, from, to, src.GateName, 1, src.Violations)
	}
	w.lastRejectedGate, w.lastRejectedRoute = src, selected.route
	pending := &workStageAttemptState{
		lastFindings:     slices.Clone(src.Violations),
		rejectedFindings: src.Violations,
		findingRefs:      findingRefsForRejection(src, src.Violations),
		lastAnnotations:  selected.annotations,
		lastGateName:     src.GateName, lastOutput: w.lastWorkOutput,
		gateFrom: from, gateTo: to, evaluationAttempt: 1,
	}
	for i, r := range rejected {
		if i != primary {
			pending.siblingGuidance += buildRetryPrompt("\nGate "+r.source.GateName, r.source.Violations, r.annotations, policy, false)
		}
	}
	w.pendingRevision = pending
	return prev, nil
}
