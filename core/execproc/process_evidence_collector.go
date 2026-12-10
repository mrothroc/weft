package execproc

import (
	"context"
	"errors"
)

// ProcessEvidenceCollector collects local launch obligations independently of the
// durable ProcessObserver. Register precedes effects; Finished is not persistence.
// Callbacks must honor their bounded context. Missing completion is unknown.
type ProcessEvidenceCollector interface {
	Register(context.Context, string) error
	Finished(context.Context, ProcessEvidence) error
}
type collectorKey struct{}

func WithProcessEvidenceCollector(ctx context.Context, collector ProcessEvidenceCollector) context.Context {
	return context.WithValue(ctx, collectorKey{}, collector)
}

// observationSink composes local collection with the unchanged durable contract.
// It never installs a pretend durable BeforeStart for a local-only collector.
type observationSink struct {
	durable ProcessObserver
	local   ProcessEvidenceCollector
}

func processObservationSink(ctx context.Context) (observationSink, bool) {
	durable, _ := ctx.Value(observerKey{}).(ProcessObserver)
	local, _ := ctx.Value(collectorKey{}).(ProcessEvidenceCollector)
	return observationSink{durable, local}, durable != nil || local != nil
}
func boundedCollection(ctx context.Context, call func(context.Context) error) error {
	bounded, cancel := context.WithTimeout(ctx, processCleanupBudget)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- call(bounded) }()
	select {
	case err := <-done:
		return err
	case <-bounded.Done():
		return bounded.Err()
	}
}
func (s observationSink) registerLaunch(ctx context.Context, nonce string) error {
	if s.durable != nil {
		if err := s.durable.BeforeStart(ctx, nonce); err != nil {
			return err
		}
	}
	if s.local != nil {
		// Registration is bookkeeping, not launch authority. Keep the durable
		// BeforeStart above on the original context. A cancelled attempt must
		// still reach cmd.Start's no-start classification and local receipt.
		return boundedCollection(context.WithoutCancel(ctx), func(ctx context.Context) error { return s.local.Register(ctx, nonce) })
	}
	return nil
}
func (s observationSink) started(ctx context.Context, id ProcessIdentity) error {
	if s.durable != nil {
		return s.durable.Started(ctx, id)
	}
	return nil
}
func (s observationSink) finished(ctx context.Context, e ProcessEvidence) error {
	// Freeze before either consumer can mutate the retained slices/diagnostics.
	local := copyProcessEvidence(e)
	var durableErr error
	if s.durable != nil {
		durableErr = s.durable.Finished(ctx, *copyProcessEvidence(e))
	}
	if durableErr != nil {
		local.DrainKnown = false
		local.Reason = "process evidence persistence failed"
	}
	var localErr error
	if s.local != nil {
		localErr = boundedCollection(ctx, func(ctx context.Context) error { return s.local.Finished(ctx, *local) })
	}
	return terminationErrors(durableErr, localErr)
}

// HasProcessEvidenceCollector is independent of durable launch persistence.
func HasProcessEvidenceCollector(ctx context.Context) bool {
	c, _ := ctx.Value(collectorKey{}).(ProcessEvidenceCollector)
	return c != nil
}

// ProcessFailureCollector optionally receives trusted completion causes outside
// cancellation-suppressed engine events, preserving the original error pointer.
type ProcessFailureCollector interface {
	ProcessFailure(context.Context, error) error
}

func collectProcessFailure(ctx context.Context, err error) error {
	var observation *ProcessObservationError
	var start *StartFailureError
	if !errors.As(err, &observation) && (!errors.As(err, &start) || start.Proof() == nil) {
		return err
	}
	local, _ := ctx.Value(collectorKey{}).(ProcessFailureCollector)
	if local == nil {
		return err
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), processCleanupBudget)
	defer cancel()
	if failure := boundedCollection(cleanup, func(ctx context.Context) error { return local.ProcessFailure(ctx, err) }); failure != nil {
		var evidence *ProcessEvidence
		if observation != nil {
			evidence = observation.Evidence
		} else {
			evidence = start.Proof()
		}
		return errors.Join(err, &ProcessObservationError{Reason: "PROCESS_EVIDENCE_PERSIST_FAILED", Evidence: evidence, Err: failure})
	}
	return err
}

// SnapshotProcessEvidence makes the same deep frozen copy used for callbacks.
func SnapshotProcessEvidence(e ProcessEvidence) ProcessEvidence { return *copyProcessEvidence(e) }
