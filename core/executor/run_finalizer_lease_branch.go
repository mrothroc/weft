package executor

import (
	"context"
	"errors"
)

// LeaseBranchRetentionReason records why a failed acquisition's lease ref was
// kept or why its disposition could not be confirmed.
type LeaseBranchRetentionReason string

const (
	leaseBranchDrainUnproven       LeaseBranchRetentionReason = "unmoved_branch_drain_unproven"
	leaseBranchHeadMoved           LeaseBranchRetentionReason = "unmoved_branch_head_moved"
	leaseBranchCheckoutChanged     LeaseBranchRetentionReason = "unmoved_branch_checkout_changed"
	leaseBranchSnapshotUnknown     LeaseBranchRetentionReason = "unmoved_branch_snapshot_unknown"
	leaseBranchEffectUnsettled     LeaseBranchRetentionReason = "unmoved_branch_effect_unsettled"
	leaseBranchDispositionBlocked  LeaseBranchRetentionReason = "unmoved_branch_disposition_blocked"
	leaseBranchEvidenceUnavailable LeaseBranchRetentionReason = "unmoved_branch_evidence_unavailable"
	leaseBranchRefChanged          LeaseBranchRetentionReason = "unmoved_branch_ref_changed"
	leaseBranchDeleteUnconfirmed   LeaseBranchRetentionReason = "unmoved_branch_delete_unconfirmed"
	leaseBranchDeliveryObserved    LeaseBranchRetentionReason = "unmoved_branch_delivery_observed"
	leaseBranchNoEngineLaunch      LeaseBranchRetentionReason = "unmoved_branch_no_engine_launch"
)

func (r LeaseBranchRetentionReason) valid() bool {
	switch r {
	case UncommittedSnapshotReason, leaseBranchDrainUnproven, leaseBranchHeadMoved,
		leaseBranchCheckoutChanged, leaseBranchSnapshotUnknown, leaseBranchEffectUnsettled,
		leaseBranchDispositionBlocked, leaseBranchEvidenceUnavailable, leaseBranchRefChanged,
		leaseBranchDeleteUnconfirmed, leaseBranchDeliveryObserved, leaseBranchNoEngineLaunch:
		return true
	default:
		return false
	}
}

type LeaseBranchDisposition struct {
	Ref    string                     `json:"ref"`
	State  string                     `json:"state"`
	Reason LeaseBranchRetentionReason `json:"reason,omitempty"`
}

const LeaseBranchRemoved = "removed"

// This context value travels only through the existing synchronous disposition
// and Cleanup ports. It is never serialized or available before terminal delivery.
type failedLeaseBranchKey struct{}

type failedLeaseBranch struct {
	finalizer        *RunFinalizer
	binding          LeaseBinding
	identity         ManagedWorkspaceIdentity
	source           string
	reported         bool
	artifactRecovery bool
	noEngineLaunch   bool
	outcome          LeaseBranchDisposition
}

var errLeaseBranchRetained = errors.New("lease branch and recovery record retained")

// NoteWorkProductDeliveryAttempt conservatively closes the removal exception
// before a stage writes work product to an artifact provider or run-state store.
func (f *RunFinalizer) NoteWorkProductDeliveryAttempt() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workProductDeliveryAttempted = true
}

func (f *RunFinalizer) LeaseBranchObservation() *LeaseBranchDisposition {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leaseBranchObservation == nil {
		return nil
	}
	copy := *f.leaseBranchObservation
	return &copy
}

func (f *RunFinalizer) failedLeaseBranch(ws *Workspace, reported bool) *failedLeaseBranch {
	if f.config.Admission == nil || ws == nil || ws.ManagedIdentity == nil || !ws.ManagedIdentity.localLeaseBranch {
		return nil
	}
	binding := f.owner.Binding()
	if (binding.Run.Placement != "adhoc" && binding.Run.Placement != "pool") ||
		binding.Run.Validate() != nil || binding.Run.Lease != binding.Lease ||
		binding.Run.RunID != ws.RunID || binding.TaskID != ws.TaskID ||
		binding.Lease != ws.ManagedIdentity.Lease {
		return nil
	}
	f.mu.Lock()
	artifactRecovery := f.artifactRecovery != nil
	noEngineLaunch := f.preparedDrain.noInvocation
	f.mu.Unlock()
	return &failedLeaseBranch{
		finalizer: f, binding: binding, identity: *ws.ManagedIdentity, source: ws.RepoURL,
		reported: reported, artifactRecovery: artifactRecovery,
		noEngineLaunch: noEngineLaunch && f.processDrain.terminalSnapshot().noInvocation,
		outcome:        LeaseBranchDisposition{Ref: ws.ManagedIdentity.Branch, State: "unconfirmed", Reason: leaseBranchDispositionBlocked},
	}
}

func (b *failedLeaseBranch) publish() {
	b.finalizer.mu.Lock()
	defer b.finalizer.mu.Unlock()
	outcome := b.outcome
	b.finalizer.leaseBranchObservation = &outcome
}

func (f *RunFinalizer) leaseBranchDrainProven() bool {
	f.mu.Lock()
	prepared := f.preparedDrain
	f.mu.Unlock()
	current := f.processDrain.terminalSnapshot()
	return prepared.allInvocationsObserved && current.allInvocationsObserved &&
		snapshotDrainProven(prepared) && snapshotDrainProven(current) &&
		SameDrainEvidence(&prepared.evidence, &current.evidence)
}

func (f *RunFinalizer) canCheckCleanTimeoutBranch() bool {
	f.mu.Lock()
	ws, snapshot := f.workspace, f.snapshot
	f.mu.Unlock()
	branch := f.failedLeaseBranch(ws, false)
	if branch == nil || !f.leaseBranchDrainProven() {
		return false
	}
	if snapshot == nil {
		return branch.binding.Run.Placement == "pool"
	}
	return snapshot.Status == SnapshotClean && snapshot.Ref == nil && !snapshot.DeadlineExceeded
}

func (b *failedLeaseBranch) blocker() LeaseBranchRetentionReason {
	if b.artifactRecovery {
		return leaseBranchDispositionBlocked
	}
	if !b.finalizer.leaseBranchDrainProven() {
		return leaseBranchDrainUnproven
	}
	b.finalizer.mu.Lock()
	defer b.finalizer.mu.Unlock()
	if b.reported || b.identity.result != nil || b.finalizer.workProductDeliveryAttempted {
		return leaseBranchDeliveryObserved
	}
	return ""
}

func (b *failedLeaseBranch) authorized(ctx context.Context) bool {
	binding, ok := LeaseBindingFromContext(ctx)
	return ok && binding.Equal(b.binding) && ctx.Err() == nil &&
		b.finalizer.owner.CanCleanup() && LeaseLossFromContext(ctx) == nil &&
		LeaseLossFromContext(b.finalizer.origin) == nil
}
