package worker

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
)

// InitialWork binds a fresh work invocation to the input verified at admission.
type InitialWork struct {
	Stage     string
	StoredRef string
	Revision  string
	Augment   func([]byte) ([]byte, error)
}

func (w *WorkflowRunner) SetInitialWork(input InitialWork) { w.initialWork = &input }

func (w *WorkflowRunner) applyInitialWork(ctx context.Context, l *executor.TaskLease, name string, visit uint64, hasInput bool) error {
	i := w.initialWork
	if i == nil {
		return nil
	}
	if name != i.Stage || visit == 0 || w.runStates == nil || i.Augment == nil {
		return executor.ErrContinuityBindingMismatch
	}
	if l.ParkedStart != nil || len(l.ResumeDecisions) > 0 || l.StageExecution != nil && l.StageExecution.Session != nil && l.StageExecution.Session.Resume != nil {
		return &executor.SessionContinuityError{Reason: "FIX_RESUME_UNSUPPORTED"}
	}
	proof := executor.VisitInput{Receipt: executor.StageInputAbsent}
	if hasInput {
		s := w.stageInput
		proof = executor.VisitInput{StoredRef: s.StoredRef, Revision: s.Revision, Receipt: s.receipt}
		if proof.StoredRef == "" && proof.Receipt == "" {
			proof.Receipt = executor.StageInputAbsent
		}
	}
	if proof.StoredRef != i.StoredRef || proof.Revision != i.Revision {
		return executor.ArtifactFailure("ARTIFACT_REVISION_CONFLICT", nil)
	}
	spec, err := i.Augment(l.TaskSpec)
	if err != nil {
		return err
	}
	state, err := w.runStates.Load(ctx, l.Run.RunID)
	if err != nil {
		return err
	}
	if state.ImportedFrom != "" || len(state.AffinitySessions) != 0 {
		return errors.New("initial work requires fresh run state")
	}
	_, err = w.runStates.Apply(ctx, state.Revision, executor.RunStateMutation{Kind: "observe_input", Stage: name, Visit: visit, Input: &proof})
	if err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	l.TaskSpec = spec
	w.initialWork = nil
	return nil
}
