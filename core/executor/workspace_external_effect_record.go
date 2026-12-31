package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type managedEntryCheckKey struct{}

// WithManagedEntryCheck binds local entry admission to the captured lease owner.
// The callback calls provider authority without taking the workspace record lock.
func WithManagedEntryCheck(ctx context.Context, confirm func(context.Context) error) context.Context {
	return context.WithValue(ctx, managedEntryCheckKey{}, confirm)
}

func confirmManagedEntry(ctx context.Context, ref LeaseRef) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	binding, bound := LeaseBindingFromContext(ctx)
	if !bound && ref == (LeaseRef{}) {
		// Standalone observation has no provider grant to renew.
		return nil
	}
	if confirm, _ := ctx.Value(managedEntryCheckKey{}).(func(context.Context) error); bound && confirm != nil && binding.Lease == ref {
		return confirm(ctx)
	}
	return &LeaseLostError{Loss: LeaseLoss{
		ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: ref,
		Reason: LeaseLossRenewalUnavailable, ObservedAt: time.Now().UTC(),
	}, Err: errors.New("managed entry requires a bound renewal check for the exact grant")}
}

// ExternalEffectRecord is a workspace recovery barrier, not an execution cursor.
type ExternalEffectRecord struct {
	AttributionVersion int    `json:"attribution_version,omitempty"`
	ManifestDigest     string `json:"manifest_digest,omitempty"`
	Scope              string `json:"scope"`
	Ordinal            uint64 `json:"ordinal"`
	Status             string `json:"status"`
	Stage              string `json:"stage"`
	Visit              uint64 `json:"visit"`
	ConfigDigest       string `json:"config_digest"`
	BaselineDigest     string `json:"baseline_digest"`
	PostDigest         string `json:"post_digest"`
}

func (r *ExternalEffectRecord) settled() bool {
	return r != nil && (r.Status == "unstarted" || r.Status == "unchanged")
}
func (r *ExternalEffectRecord) valid() bool {
	if r == nil || (r.Scope != ExternalEffectScope && r.Scope != ExternalEffectScopeAttested) {
		return false
	}
	if r.AttributionVersion != 0 && !validEffectAttributionVersion(r.AttributionVersion) {
		return false
	}
	if r.Status == "unstarted" {
		return r.Ordinal == 0 && r.ConfigDigest == "" && r.BaselineDigest == "" && r.PostDigest == "" && r.AttributionVersion == 0 && r.ManifestDigest == ""
	}
	if r.Ordinal == 0 || len(r.ConfigDigest) != 64 || len(r.BaselineDigest) != 64 {
		return false
	}
	return (r.Status == "pending" && r.PostDigest == "") || ((r.Status == "unchanged" || r.Status == "violation") && len(r.PostDigest) == 64)
}

func (r *ExternalEffectRecord) matchesPending(marker *ExternalEffectRecord) bool {
	return r != nil && marker != nil && r.Status == "pending" && *r == *marker
}

func (r *ExternalEffectRecord) attributed() bool {
	return r != nil && validEffectAttributionVersion(r.AttributionVersion) && len(r.ManifestDigest) == 64 && validResultObjectID(r.ManifestDigest)
}

// ExternalEffectHeld is independent of lease expiry or disposition release.
func (r WorktreeRecord) ExternalEffectHeld() bool {
	return (r.EntryClosed || r.OwnerVerifiedPreEntry != nil) && !r.PreEntryDiscardVerified() ||
		r.RecoveryCause != "" || r.ExternalEffect != nil && !r.ExternalEffect.settled()
}

func (r WorktreeRecord) validPreEntryProofShape() bool {
	return r.Version >= worktreeRecordPreEntryVersion && r.Version <= WorktreeRecordVersion && r.EntryClosed && r.ExternalEffect.valid() &&
		r.ExternalEffect.Status == "unstarted" && r.OwnerVerifiedPreEntry != nil &&
		r.OwnerVerifiedPreEntry.Token != "" && r.OwnerVerifiedPreEntry.Generation != ""
}

// PreEntryDiscardVerified reports whether the owner confirmed pre-entry for
// this closed acquisition. It authorizes no re-entry.
func (r WorktreeRecord) PreEntryDiscardVerified() bool {
	if r.State != worktreeRecordReady || r.RecoveryDisposition != WorktreeInspectionOnly ||
		r.RecoveryCause != "" || !r.validPreEntryProofShape() {
		return false
	}
	ref, ok := r.LeaseReference()
	return ok && *r.OwnerVerifiedPreEntry == ref
}
func knownWorktreeRecoveryCause(reason string) bool {
	_, known := externalEffectRecoveryCauses[reason]
	return known
}

// BoundedExternalEffectRecoveryCause returns an operator-facing cause code
// suitable for durable recovery metadata.
func BoundedExternalEffectRecoveryCause(reason string) string {
	if knownWorktreeRecoveryCause(reason) {
		return reason
	}
	return "evidence_unavailable"
}

// recordWorktreeRecoveryCause is a best-effort observation of a still-owned
// workspace. It shares the pending writer's lock and exact renewal fence.
func recordWorktreeRecoveryCause(ctx context.Context, ws *Workspace, ref LeaseRef, reason string) {
	if ws == nil || ws.ManagedIdentity == nil || ref == (LeaseRef{}) || CheckRunAuthority(ctx, nil) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultExternalEffectEndpointTimeout)
	defer cancel()
	unlock, err := lockWorkspaceRecord(ctx, ws)
	if err != nil {
		return
	}
	defer unlock()
	record, err := managedWorkspaceIdentity(ws, ref)
	if err != nil || record.ExternalEffect == nil || record.RecoveryCause != "" {
		return
	}
	reason = BoundedExternalEffectRecoveryCause(reason)
	if err := confirmManagedEntry(ctx, ref); err != nil {
		return
	}
	if context.Cause(ctx) != nil || CheckRunAuthority(ctx, nil) != nil {
		return
	}
	// A started record from before attribution cannot be rewritten as if
	// it carried a validated manifest.
	if record.ExternalEffect.Status != "unstarted" && !record.ExternalEffect.attributed() {
		return
	}
	record.Version, record.RecoveryCause = WorktreeRecordVersion, reason
	_ = writeWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName), *record)
}

func lockWorkspaceRecord(ctx context.Context, ws *Workspace) (func(), error) {
	var common string
	if ws.ManagedIdentity != nil {
		common = ws.ManagedIdentity.RepositoryCommonDir
		record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
		if err != nil {
			return nil, &WorkspaceResultRecoveryError{Err: err}
		}
		canonical, err := filepath.EvalSymlinks(common)
		if err != nil {
			return nil, &WorkspaceResultRecoveryError{Err: err}
		}
		if canonical != common || record.CommonDir != common {
			return nil, &WorkspaceResultRecoveryError{Err: errors.New("workspace repository identity changed")}
		}
	} else {
		var err error
		common, err = worktreeCommonDirectory(ctx, ws.RepoURL)
		if err != nil {
			return nil, &WorkspaceResultRecoveryError{Err: err}
		}
	}
	return lockWorktreeRecordDirectory(ctx, common, ws.ID)
}
func updateEffectRecord(ctx, attemptCtx context.Context, ws *Workspace, lease LeaseRef, mutate func(*WorktreeRecord) error) error {
	if err := CheckRunAuthority(ctx, nil); err != nil {
		return err
	}
	unlock, err := lockWorkspaceRecord(ctx, ws)
	if err != nil {
		return err
	}
	defer unlock()
	r, err := managedWorkspaceIdentity(ws, lease)
	if err != nil {
		return &WorkspaceResultRecoveryError{Err: err}
	}
	if r.Version == worktreeFleetVersion || r.Version == worktreeRecordLeaseBranchVersion || r.Version == worktreeRecordPreEntryVersion || r.Version == worktreeRecordAttributionVersion || (r.Version == 4 && r.ExternalEffect != nil && r.ExternalEffect.Status == "unstarted") {
		r.Version = WorktreeRecordVersion
	}
	if r.Version != WorktreeRecordVersion {
		return errors.New("legacy observation evidence unavailable")
	}
	if err := mutate(r); err != nil {
		return err
	}
	if r.ExternalEffect != nil && r.ExternalEffect.Status == "pending" {
		if err := confirmManagedEntry(ctx, lease); err != nil {
			return err
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if err := context.Cause(attemptCtx); err != nil {
			return err
		}
	}
	if err := CheckRunAuthority(ctx, nil); err != nil {
		return err
	}
	return writeWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName), *r)
}
func CheckExternalEffectsSettled(ctx context.Context, ws *Workspace, lease LeaseRef) error {
	if ws == nil || ws.ManagedIdentity == nil {
		return nil
	}
	e := effectEvidence(TaskLease{Run: RunBinding{RunID: ws.RunID}}, ws, ExternalEffectInvocation{})
	e.Reason = "unsettled_invocation"
	unlock, err := lockWorkspaceRecord(ctx, ws)
	if RunDeadlineExceeded(ctx) && (errors.Is(err, errRunDeadline) || errors.Is(err, context.DeadlineExceeded)) {
		// A cancelled read says nothing about whether an invocation is pending.
		// Recheck under the same lease before allowing terminal settlement.
		check, cancel := context.WithTimeout(budgetFrom(ctx).authority, TerminalDrainBudget)
		defer cancel()
		unlock, err = lockWorkspaceRecord(check, ws)
	}
	if err == nil {
		defer unlock()
		var r *WorktreeRecord
		r, err = managedWorkspaceIdentity(ws, lease)
		if err == nil {
			unstartedV4 := r.Version == 4 && r.ExternalEffect != nil && r.ExternalEffect.Status == "unstarted"
			if r.RecoveryCause != "" {
				e.Reason = r.RecoveryCause
				err = errors.New("recorded recovery cause requires inspection")
			} else if r.ExternalEffect == nil || (r.Version < worktreeRecordAttributionVersion && !unstartedV4) {
				e.Reason = "legacy_unobserved"
				err = errors.New("observation evidence unavailable")
			} else if !r.ExternalEffect.settled() {
				err = errors.New("invocation requires inspection")
			} else {
				err = checkEffectManifest(r)
			}
		}
	}
	if err != nil {
		return &ExternalEffectRecoveryError{Evidence: e, Err: err}
	}
	return nil
}

// CheckCheckpointExternalEffects refuses missing evidence under an explicitly
// managed provider, before expiry handling or rehydration can erase uncertainty.
// A workspace path that is not absolute locates no evidence; it is refused
// rather than resolved against the process working directory.
func CheckCheckpointExternalEffects(ctx context.Context, cp *GateCheckpoint, required bool) error {
	r, err := checkpointWorktreeRecord(cp)
	if !required && os.IsNotExist(err) {
		return nil
	}
	e := ExternalEffectEvidence{Scope: ExternalEffectScope, Worktree: cp.WorkspacePath, Reason: "unsettled_invocation"}
	if r != nil {
		e.Branch = "refs/heads/" + r.Branch
		e.RunID = r.RunID
	}
	if err == nil {
		if r.RecoveryCause != "" {
			e.Reason = r.RecoveryCause
			err = errors.New("recorded recovery cause requires inspection")
		} else if r.Version < worktreeRecordAttributionVersion || r.ExternalEffect == nil || !r.ExternalEffect.settled() {
			err = errors.New("saved invocation evidence unavailable")
		} else {
			err = checkEffectManifest(r)
		}
	}
	if err != nil {
		return &ExternalEffectRecoveryError{Evidence: e, Err: err}
	}
	return nil
}

// checkpointWorktreeRecord reads the allocation record beside a checkpoint's
// workspace and binds it to the checkpoint's acquisition: lease token and
// generation, task and root. It is the one binding resume trusts, for both
// external-effect evidence and the result identity. A path that is not
// absolute locates no record and is never resolved against the working
// directory. A read failure is returned unwrapped so callers can tell absence;
// a record that reads but does not bind is returned with the mismatch error.
func checkpointWorktreeRecord(cp *GateCheckpoint) (*WorktreeRecord, error) {
	if cp == nil {
		return nil, errors.New("checkpoint unavailable")
	}
	if !filepath.IsAbs(cp.WorkspacePath) {
		return nil, fmt.Errorf("checkpoint workspace path %q is not absolute", cp.WorkspacePath)
	}
	r, err := readWorktreeRecord(filepath.Join(filepath.Dir(cp.WorkspacePath), worktreeRecordFileName))
	if err != nil {
		return nil, err
	}
	ref, ok := r.LeaseReference()
	if !ok || ref.Token != cp.LeaseToken || ref.Generation != cp.LeaseGeneration || r.TaskID != cp.TaskID || r.RootDir != cp.WorkspacePath {
		return r, errors.New("saved workspace acquisition mismatch")
	}
	return r, nil
}
