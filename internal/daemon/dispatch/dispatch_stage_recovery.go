package dispatch

import (
	"context"
	"encoding/json"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

// stageRecoveryIdentityInput binds the admission digest to the crashed review
// this dispatch resumes, overriding any other identity input.
func (p *PreparedDispatch) stageRecoveryIdentityInput(input DispatchInput, fallback any) any {
	if p.recovery == nil {
		return fallback
	}
	return struct {
		Input    DispatchInput
		Recovery *daemonproto.StageRecovery
	}{input, p.recovery}
}

// applyStageRecoveryPredecessor names the recovered run on the admission.
func (p *PreparedDispatch) applyStageRecoveryPredecessor(candidate *admissionstore.Candidate) {
	if p.recovery != nil {
		candidate.PredecessorRunID = p.recovery.Publication.Binding.RunID
	}
}

// marshalStageRecoveryFrozenRequest freezes the request, including the
// stage-recovery record, for admission replay.
func (p *PreparedDispatch) marshalStageRecoveryFrozenRequest() ([]byte, error) {
	// The digest above binds the handoff. Continuations must never inherit it.
	frozenInput := p.input
	frozenInput.ClaimHandoff = daemonproto.ClaimHandoff{}
	return json.Marshal(struct {
		Recovery                 *daemonproto.StageRecovery `json:",omitempty"`
		Input                    DispatchInput
		Spec                     json.RawMessage
		Workflow                 *executor.WorkflowSpec
		Execution                *executor.TaskContract         `json:",omitempty"`
		RangePlan                *worker.WorkflowRangePlan      `json:",omitempty"`
		RangePosition            *daemonproto.TaskRangePosition `json:",omitempty"`
		Predecessor              *runstate.RangeHandoff         `json:",omitempty"`
		DispatchEffectiveTimeout time.Duration
		Fix                      *fixPlan `json:",omitempty"`
		DispatchTimeoutSource    string
	}{p.recovery, frozenInput, p.spec, p.workflow, p.frozenExecutionContract(), p.rangePlan, p.rangePosition, p.rangePredecessor, p.dispatchTimeout, p.fix, string(p.dispatchTimeoutSource)})
}

// checkStageRecovery refuses a submit whose recovery record no longer matches
// the authority before any lease or binding exists.
func (p *PreparedDispatch) checkStageRecovery(ctx context.Context, authority *adhoclease.Store) error {
	if p.recovery == nil {
		return nil
	}
	return authority.CheckStageRecovery(ctx, *p.recovery)
}

// taskBindingActor returns the actor for the new task binding: a crashed review
// resumes under its original actor, over a range author and below a parked
// continuation.
func (p *PreparedDispatch) taskBindingActor(grant adhoclease.Grant) string {
	actor := p.rangeAuthor(grant.OwnerID)
	if p.recovery != nil {
		actor = p.recovery.Publication.Binding.Actor
	}
	if p.parked != nil {
		actor = ContinuationActor(p.parked.start, grant.Run.RunID)
	}
	return actor
}

// wireStageRecovery exposes crash evidence to task coordination and imports the
// recorded crashed stage into the new run's state before execution starts.
func (p *PreparedDispatch) wireStageRecovery(ctx context.Context, coordination *taskcoord.Adapter, writer *runstate.Writer, grant adhoclease.Grant, def *process.ProcessDefinition) error {
	if !p.recoverable || coordination == nil {
		return nil
	}
	coordination.CrashEvidence = func(ctx context.Context) *daemonproto.StageCrash {
		state, err := writer.Load(ctx, grant.Run.RunID)
		if err != nil {
			return nil
		}
		return daemonproto.CrashEvidence(state)
	}
	if p.recovery == nil {
		return nil
	}
	r := p.recovery
	return writer.ImportCrash(executor.WithLeaseBinding(ctx, grant.Binding()), *r, *def.States[r.Crash.Anchor].ArtifactHook)
}

// recordStageRecoveryAuthorship retains the assessment produced for a recovered
// run so it travels in the dispatch outcome.
func (p *PreparedDispatch) recordStageRecoveryAuthorship(coordination *taskcoord.Adapter, out *DispatchOutcome) {
	if p.recovery != nil && coordination != nil {
		if assessment := coordination.Implementation.Load(); assessment != nil {
			out.Authorship = assessment
		}
	}
}
