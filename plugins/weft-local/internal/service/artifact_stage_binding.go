package service

import (
	"context"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type inRunAttestationProof struct{ actor, parent, task string }

// RunArtifact performs one artifact hook effect for an executing run, inside a
// transaction whose placement fence the caller already holds: ad hoc holds its
// task guard and effect gate, pool holds the acquisition's lease mutation. The
// executing parent actor, run and execution come from that fence, never from
// the request. Both placements feed the same attestation proof and hook.
type RunArtifact struct {
	StageRead          func(context.Context, executor.ArtifactBinding) (executor.RunState, error)
	ReferenceOperation *daemonproto.AdhocEffectOperation
	Root               string
	StoreID            string
	Parent             string
	Run                executor.RunBinding
	Execution          string
	// Guard rechecks the placement's own fence before an independent reviewer
	// is admitted; nil when the surrounding transaction is the fence.
	Guard func(context.Context, storage.Store) error
}

// Invoke returns the validated acknowledgment, or the typed effect error after
// which the caller rolls the effect back; it never retries.
func (a RunArtifact) Invoke(ctx context.Context, tx storage.Store, tasks *TaskService, r executor.ArtifactRequest, feedbackVersion int) (*executor.ArtifactAck, error) {
	b := r.Binding
	if b.RunID != a.Run.RunID || b.Attempt != a.Run.Attempt || b.Generation != a.Run.Lease.Generation {
		return nil, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	}
	var proof *inRunAttestationProof
	if b.Actor != a.Parent {
		var err error
		if proof, err = a.attestation(ctx, tx, r); err != nil {
			return nil, err
		}
	}
	ack, err := (ArtifactHookService{Store: tx, Tasks: tasks, proof: proof}).Invoke(ctx, r, b.Actor)
	if err != nil {
		return nil, err
	}
	switch {
	case feedbackVersion == 0:
		ack.Findings = nil
	case feedbackVersion < daemonproto.ArtifactFeedbackIdentityVersion:
		for i := range ack.Findings {
			ack.Findings[i].RuleID = ""
			ack.Findings[i].TargetAnchor = ""
		}
	}
	if err = executor.ValidateArtifactAck(r, ack); err != nil {
		return nil, err
	}
	if err = daemonproto.ValidateArtifactFeedback(feedbackVersion, ack); err != nil {
		return nil, err
	}
	return &ack, nil
}

// attestation admits an independent reviewer only against the run's live
// RunState visit and the parent's claim and lock.
func (a RunArtifact) attestation(ctx context.Context, tx storage.Store, r executor.ArtifactRequest) (*inRunAttestationProof, error) {
	if (a.StageRead == nil && a.ReferenceOperation == nil) || r.Hook.Handler != "design.attest" {
		return nil, executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
	}
	if a.Guard != nil {
		if err := a.Guard(ctx, tx); err != nil {
			return nil, err
		}
	}
	if a.ReferenceOperation != nil {
		op := a.ReferenceOperation
		if op.Stage == nil {
			return nil, executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
		}
		if err := daemonproto.ValidateAdhocStageWitness(*op.Stage, *op, r); err != nil {
			return nil, err
		}
	} else {
		state, err := a.StageRead(ctx, r.Binding)
		if err != nil {
			return nil, err
		}
		if state.Context.ScopeID != a.Root || state.Context.Subject.Store != a.StoreID {
			return nil, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
		}
		if err = runstate.ValidateStageBinding(state, r, a.Parent, a.Run, a.Execution); err != nil {
			return nil, err
		}
	}
	task, err := tx.GetTask(ctx, r.Binding.TaskRef)
	if err != nil {
		return nil, err
	}
	if task.ClaimedBy != a.Parent || task.LockedBy != a.Parent {
		return nil, executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
	}
	return &inRunAttestationProof{actor: r.Binding.Actor, parent: a.Parent, task: r.Binding.TaskRef}, nil
}

// runArtifact is the ad hoc coordinator's view of RunArtifact.
func (c *AdhocTaskCoordinator) runArtifact(p daemonproto.AdhocEffectParams) RunArtifact {
	op := p.Operation
	run := executor.RunBinding{RunID: op.Run.RunID, Attempt: op.Run.Attempt, DispatchedAt: op.Run.DispatchedAt, Placement: op.Run.Placement, PredecessorRunID: op.Run.PredecessorRunID, Lease: executor.LeaseRef{Generation: op.LeaseGeneration}}
	return RunArtifact{ReferenceOperation: &op, Root: c.Root, StoreID: c.StoreID, Parent: op.ActorID, Run: run, Execution: op.ExecutionID, Guard: func(ctx context.Context, tx storage.Store) error {
		_, err := sqlite.RequireAdhocReferenceGuard(ctx, tx, p)
		return err
	}}
}
