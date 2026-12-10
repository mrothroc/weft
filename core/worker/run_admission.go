package worker

import (
	"context"
	"fmt"
	"time"
	"wefthq.dev/weft/core/executor"
)

// RunAdmissionError refuses local capture without publishing execution authority.
// It is never eligible for a fallback terminal report or evidence cleanup.
type RunAdmissionError struct{ Cause error }

func (e *RunAdmissionError) Error() string {
	return fmt.Sprintf("worker run admission refused: %v", e.Cause)
}
func (e *RunAdmissionError) Unwrap() error { return e.Cause }

// RunBindingResolver resolves an authenticated saved grant without acquisition or renewal.
// Missing support refuses checkpoint capture and startup polling; retained
// evidence stays intact and identity is never synthesized.
type RunBindingResolver interface {
	ResolveRunBinding(context.Context, executor.LeaseBinding) (executor.RunBinding, error)
}

func (w *WorkerLoop) refuseRunAdmission(ctx context.Context, lease *executor.TaskLease, release func(), cause error) error {
	if release != nil {
		release()
	}
	if lease != nil && lease.LeaseToken != "" && lease.LeaseGeneration != "" {
		// Only the provider's top-level exact grant is used for compensation.
		w.declineBinding(ctx, executor.LeaseBinding{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}})
	}
	if _, ok := cause.(*RunAdmissionError); ok {
		return cause
	}
	return &RunAdmissionError{Cause: cause}
}
func (w *WorkerLoop) resolveSavedRun(ctx context.Context, binding executor.LeaseBinding) (executor.RunBinding, error) {
	resolver, ok := w.leaser.(RunBindingResolver)
	if !ok {
		return executor.RunBinding{}, &RunAdmissionError{Cause: fmt.Errorf("%w: saved grant resolver unavailable", executor.ErrInvalidRunBinding)}
	}
	lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	type reply struct {
		run executor.RunBinding
		err error
	}
	ch := make(chan reply, 1)
	go func() { run, err := resolver.ResolveRunBinding(lookup, binding); ch <- reply{run, err} }()
	select {
	case result := <-ch:
		if result.err != nil {
			return executor.RunBinding{}, &RunAdmissionError{Cause: result.err}
		}
		lease := executor.TaskLease{Run: result.run, LeaseToken: binding.Lease.Token, LeaseGeneration: binding.Lease.Generation}
		if err := executor.ValidateRunBindingForLease(lease); err != nil {
			return executor.RunBinding{}, &RunAdmissionError{Cause: err}
		}
		return result.run, nil
	case <-lookup.Done():
		return executor.RunBinding{}, &RunAdmissionError{Cause: lookup.Err()}
	}
}
