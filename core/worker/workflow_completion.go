package worker

import (
	"context"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

// workflowCompletion belongs to one invocation, never to the shared runner.
type workflowCompletion struct {
	noChangeCandidate *executor.WorkspaceResultRef
	gateEvaluations   int
	evaluatedPass     bool
	unavailableGates  []executor.UnavailableGateSummary
	gateEvidence      []evaluatedGateEvidence
	budget            *executor.RevisionBudget
}

type evaluatedGateEvidence struct {
	gate.GateResult
	ref executor.WorkspaceResultRef
}

func (s *workflowCompletion) clearGateEvidence(name string) {
	s.gateEvidence = slices.DeleteFunc(s.gateEvidence, func(e evaluatedGateEvidence) bool {
		return e.GateName == name
	})
}

func (s *workflowCompletion) recordGateEvidence(snapshot *executor.WorkspaceGateSnapshot, result *gate.RunResult) {
	if snapshot == nil || !snapshot.Managed || snapshot.Dirty || !result.Accepted {
		return
	}
	for _, gr := range result.Results {
		if gr.IsEvaluatedPass() && len(gr.Evidence) != 0 {
			s.gateEvidence = append(s.gateEvidence, evaluatedGateEvidence{gr, snapshot.ResultRef})
		}
	}
}

func (s *workflowCompletion) resultGateEvidence(ref *executor.WorkspaceResultRef) []gate.GateResult {
	var results []gate.GateResult
	if ref != nil {
		for _, e := range s.gateEvidence {
			if e.ref == *ref {
				results = append(results, e.GateResult)
			}
		}
	}
	return results
}

// SetCompletionEvidenceQuestion configures the active provider's guidance for
// an evidence escalation. Set it before starting a run.
func (w *WorkflowRunner) SetCompletionEvidenceQuestion(lookup func(context.Context) (string, error)) {
	w.completionEvidenceQuestion = lookup
}

// SetCompletionEvidenceQuestion configures guidance for normal and resumed runs.
func (w *WorkerLoop) SetCompletionEvidenceQuestion(lookup func(context.Context) (string, error)) {
	w.workflowRunner.SetCompletionEvidenceQuestion(lookup)
}

func requiresCompletionEvidence(gated, evaluatedPass bool) bool {
	return gated && !evaluatedPass
}

func (w *WorkflowRunner) missingCompletionEvidenceQuestion(ctx context.Context) (string, error) {
	if w != nil && w.completionEvidenceQuestion != nil {
		question, err := w.completionEvidenceQuestion(ctx)
		if err != nil {
			return "", &executor.RunStateRecoveryError{Err: err}
		}
		if strings.TrimSpace(question) != "" {
			return question, nil
		}
	}
	return "No gate produced an evaluated pass. Configure an applicable gate and rerun.", nil
}

func (w *WorkflowRunner) escalateMissingCompletionEvidence(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, def *process.ProcessDefinition, from string) error {
	question, err := w.missingCompletionEvidenceQuestion(ctx)
	if err != nil {
		return err
	}
	if err := w.finalizer.Check(ctx, nil); err != nil {
		return err
	}
	from = firstNonEmpty(from, def.Initial)
	state, handler := findEscalationState(def, from)
	metadata := buildStateEscalationMetadata(firstNonEmpty(state, from), handler, workspace)
	reason := executor.EscalationReasonNoEvaluatedGatePass
	metadata["reason"] = reason
	event, err := w.buildHumanReviewEvent(ctx, lease, workspace, firstNonEmpty(state, from), handler, reason, question, nil, metadata)
	if err != nil {
		return err
	}
	return w.submitHumanReviewEvent(ctx, event, reason)
}

func (s *workflowCompletion) summary() *executor.CompletionSummary {
	// Snapshot values so reporters do not retain pointers into mutable run state.
	gates, used := s.gateEvaluations, s.budget.Used()
	return &executor.CompletionSummary{
		UnavailableGates: slices.Clone(s.unavailableGates),
		GateEvaluations:  &gates, Revisions: &used, Scope: executor.CompletionScopeCurrentRun,
	}
}

// validatedNoChangeCandidate ties an evaluated verdict to the inspected result.
func validatedNoChangeCandidate(input WorkflowGateInput, results []gate.GateResult) *executor.WorkspaceResultRef {
	if input.WorkspaceSnapshot == nil || !input.WorkspaceSnapshot.Managed || input.WorkspaceSnapshot.Dirty {
		return nil
	}
	for _, result := range results {
		if result.NoChangeValidated && result.IsEvaluatedPass() {
			ref := input.WorkspaceSnapshot.ResultRef
			return &ref
		}
	}
	return nil
}
