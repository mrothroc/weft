package daemonproto

import (
	"crypto/sha256"
	"encoding/hex"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

// ValidateAdhocStageState is the one neutral stage-state verifier. Host callers
// own the state read and grant; providers receive only a signed witness.
func ValidateAdhocStageState(state executor.RunState, r executor.ArtifactRequest, parent string, run executor.RunBinding, execution string) error {
	fail := func() error { return executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil) }
	b := r.Binding
	if state.RunID != run.RunID || b.RunID != run.RunID || b.Attempt != run.Attempt || b.Generation != run.Lease.Generation || state.Context.Subject.TaskRef != b.TaskRef || state.Context.AuthorRef != parent || state.Context.Workflow.SHA256 != b.WorkflowDigest || state.Context.ExecutionID != execution || b.Visit == 0 || b.Visit != uint64(len(state.StageVisits)) {
		return fail()
	}
	v := state.StageVisits[b.Visit-1]
	sum := sha256.Sum256([]byte(run.Lease.Token))
	if v.Status != "in_flight" || v.ActorRef != b.Actor || v.Stage != b.Stage || v.Attempt != b.Attempt || v.Generation != b.Generation || v.ExecutionID != execution || v.GrantFingerprint != hex.EncodeToString(sum[:]) || v.IndependentOf == "" || v.Anchor != "" {
		return fail()
	}
	if v.ArtifactDeclarationDigest != executor.ArtifactDeclarationDigest(process.State{Outputs: r.Outputs, ArtifactHook: &r.Hook}) {
		return fail()
	}
	a, ok := state.AffinitySessions[v.IndependentOf]
	if !ok || a.Principal == b.Actor || b.Actor == parent {
		return fail()
	}
	if v.Mode == executor.FreshProcessMode {
		if v.Number != b.Visit || !state.ValidFreshVisit(v, run.Placement) || !freshPhase(r.Phase, v.LaunchNonce) {
			return fail()
		}
		return nil
	}
	if v.Mode != "engine" || v.Adapter != "" || v.LaunchNonce != "" {
		return fail()
	}
	if r.Phase == "publish" && (v.Session.SessionID == "" || v.Session.Principal != b.Actor || v.Session.SessionID == a.SessionID || v.SelectedEngine != v.Session.Engine) {
		return fail()
	}
	return nil
}

func NewAdhocStageWitness(state executor.RunState, r executor.ArtifactRequest, parent string, run executor.RunBinding, execution, fingerprint string) (*AdhocStageWitness, error) {
	if err := ValidateAdhocStageState(state, r, parent, run, execution); err != nil {
		return nil, err
	}
	v := state.StageVisits[r.Binding.Visit-1]
	a := state.AffinitySessions[v.IndependentOf]
	w := &AdhocStageWitness{Version: 1, ProofKind: "independent_stage", RunStateRevision: state.Revision, ScopeID: state.Context.ScopeID, StoreID: state.Context.Subject.Store, TaskRef: state.Context.Subject.TaskRef, RunID: run.RunID, Attempt: run.Attempt, LeaseGeneration: run.Lease.Generation, LeaseFingerprint: fingerprint, ExecutionID: execution, ParentActor: parent, ActingActor: r.Binding.Actor, WorkflowDigest: r.Binding.WorkflowDigest, Stage: v.Stage, Visit: r.Binding.Visit, VisitCount: uint64(len(state.StageVisits)), VisitStatus: v.Status, VisitMode: v.Mode, Anchor: v.Anchor, IndependentOf: v.IndependentOf, ArtifactDeclarationDigest: v.ArtifactDeclarationDigest, AnchorPrincipal: a.Principal, AnchorPresent: true, SessionPresent: v.Session.SessionID != "", SessionPrincipal: v.Session.Principal, SelectedEngine: v.SelectedEngine, SessionEngine: v.Session.Engine, SessionDistinctFromAnchor: v.Session.SessionID != a.SessionID}
	if v.Mode == executor.FreshProcessMode {
		w.Version, w.ProofKind = 2, executor.FreshProcessMode
		w.Adapter, w.AnchorEngine, w.LaunchNonce = v.Adapter, a.Engine, v.LaunchNonce
		w.SessionDistinctFromAnchor = false
	}
	return w, nil
}

func ValidateAdhocStageWitness(w AdhocStageWitness, op AdhocEffectOperation, r executor.ArtifactRequest) error {
	fail := func() error { return executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil) }
	b := r.Binding
	if w.RunStateRevision == 0 || w.ScopeID != op.Scope.SourceRoot || w.StoreID != op.Scope.StoreID || w.TaskRef != op.Scope.TaskRef || w.TaskRef != b.TaskRef || w.RunID != op.Run.RunID || w.RunID != b.RunID || w.Attempt != op.Run.Attempt || w.Attempt != b.Attempt || w.LeaseGeneration != op.LeaseGeneration || w.LeaseGeneration != b.Generation || w.LeaseFingerprint != op.LeaseFingerprint || w.ExecutionID != op.ExecutionID || w.ParentActor != op.ActorID || w.ActingActor != b.Actor || w.ActingActor == w.ParentActor || w.WorkflowDigest != b.WorkflowDigest || w.Stage != b.Stage || w.Visit == 0 || w.Visit != b.Visit || w.Visit != w.VisitCount || w.VisitStatus != "in_flight" || w.Anchor != "" || w.IndependentOf == "" || !w.AnchorPresent || w.AnchorPrincipal == w.ActingActor || w.ArtifactDeclarationDigest != executor.ArtifactDeclarationDigest(process.State{Outputs: r.Outputs, ArtifactHook: &r.Hook}) {
		return fail()
	}
	if w.Version == 2 {
		if w.ProofKind != executor.FreshProcessMode || w.VisitMode != executor.FreshProcessMode || w.ActingActor == "" || w.ParentActor == "" || w.AnchorPrincipal != w.ParentActor ||
			!executor.ValidFreshEngines(op.Run.Placement, w.Adapter, w.SelectedEngine, w.AnchorEngine) || !freshPhase(r.Phase, w.LaunchNonce) ||
			w.SessionPresent || w.SessionDistinctFromAnchor || w.SessionPrincipal != "" || w.SessionEngine != "" {
			return fail()
		}
		return nil
	}
	if w.Version != 1 || w.ProofKind != "independent_stage" || w.VisitMode != "engine" || w.AnchorEngine != "" || w.Adapter != "" || w.LaunchNonce != "" {
		return fail()
	}
	if r.Phase == "publish" && (!w.SessionPresent || w.SessionPrincipal != w.ActingActor || !w.SessionDistinctFromAnchor || w.SelectedEngine != w.SessionEngine) {
		return fail()
	}
	return nil
}

func freshPhase(phase, nonce string) bool {
	return phase == "prepare" && nonce == "" || phase == "publish" && executor.ValidLaunchNonce(nonce)
}
