package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// The producer's recovery decision needs the typed drain proof as well as the
// existing timeout classification. A reason string cannot supply that proof.
func TestSchedulerProducer_DrainProofSurvivesExecutionTimeout(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Contract.ExecutionTimeout = 20 * time.Millisecond
	unconfirmed := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("observed descendant absence is unconfirmed")}
	f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
		<-ctx.Done()
		return gate.StageOutput{}, unconfirmed
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := f.runner(false, nil).RunWorkflow(ctx, f.lease)
	if !errors.Is(err, executor.ErrExecutionTimeout) {
		t.Fatalf("existing timeout precedence changed: %v", err)
	}
	var retained *execproc.ProcessObservationError
	if !errors.As(err, &retained) || retained != unconfirmed {
		t.Fatalf("typed drain proof was discarded at timeout: error=%v failure_reports=%v inspection_events=%d; provider receives no distinction between proved stop and unconfirmed drain", err, f.backend.reasons, len(f.backend.events))
	}
}
