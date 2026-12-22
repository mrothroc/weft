package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type SnapshotStatus string

const (
	SnapshotClean                       SnapshotStatus = "clean"
	SnapshotNoEligibleChanges           SnapshotStatus = "no_eligible_changes"
	SnapshotDrainUnproven               SnapshotStatus = "drain_unproven"
	SnapshotCaptureFailed               SnapshotStatus = "capture_failed"
	SnapshotPublicationUnconfirmed      SnapshotStatus = "publication_unconfirmed"
	SnapshotInspectionRecordUnavailable SnapshotStatus = "inspection_record_unavailable"
)

type SnapshotObservation struct {
	Ref              *WorkspaceResultRef `json:"result_reference,omitempty"`
	Status           SnapshotStatus      `json:"snapshot_status,omitempty"`
	DeadlineExceeded bool                `json:"snapshot_deadline_exceeded,omitempty"`
}

// UncommittedSnapshotPermit is minted only by the finalizer and grants one
// effect for an exact acquisition. The native owner adds its effect-time check.
type UncommittedSnapshotPermit struct {
	binding   LeaseBinding
	workspace *Workspace
	at        time.Time
	used      *atomic.Bool
	check     func(context.Context) error
}

func (p UncommittedSnapshotPermit) WithAuthorityCheck(check func(context.Context) error) UncommittedSnapshotPermit {
	p.check = check
	return p
}

func (p UncommittedSnapshotPermit) validate(ctx context.Context, ws *Workspace) error {
	binding, ok := LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(p.binding) || binding.Run.Placement != "adhoc" ||
		p.workspace == nil || p.workspace != ws || p.check == nil || p.at.IsZero() {
		return ErrInvalidRunBinding
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := CheckRunAuthority(ctx, nil); err != nil {
		return err
	}
	return p.check(ctx)
}

type WorkspaceSnapshotWriter interface {
	SnapshotUncommitted(context.Context, *Workspace, UncommittedSnapshotPermit) (SnapshotObservation, error)
}

// PreserveWorkspaceSnapshotWriter forwards only the managed snapshot capability
// through projections that already retain the managed workspace effect ports.
func PreserveWorkspaceSnapshotWriter(base Provisioner, writer WorkspaceSnapshotWriter) Provisioner {
	if writer == nil {
		return base
	}
	if managed, ok := base.(LeaseWorkspaceProvisioner); ok {
		projected := struct {
			LeaseWorkspaceProvisioner
			WorkspaceSnapshotWriter
		}{managed, writer}
		if reconciler, ok := base.(WorkspaceResultReconciler); ok {
			return struct {
				LeaseWorkspaceProvisioner
				WorkspaceSnapshotWriter
				WorkspaceResultReconciler
			}{projected, writer, reconciler}
		}
		return projected
	}
	disposition, d := base.(WorkspaceDispositionRecorder)
	verified, v := base.(TeardownVerifier)
	renewal, n := base.(WorkspaceRenewalRecorder)
	if !d || !v || !n {
		return base
	}
	projected := struct {
		Provisioner
		WorkspaceDispositionRecorder
		TeardownVerifier
		WorkspaceRenewalRecorder
		WorkspaceSnapshotWriter
	}{base, disposition, verified, renewal, writer}
	if reconciler, ok := base.(WorkspaceResultReconciler); ok {
		return struct {
			Provisioner
			WorkspaceDispositionRecorder
			TeardownVerifier
			WorkspaceRenewalRecorder
			WorkspaceSnapshotWriter
			WorkspaceResultReconciler
		}{base, disposition, verified, renewal, writer, reconciler}
	}
	return projected
}

func (f *RunFinalizer) timeoutSnapshotWriter(request Finalization) WorkspaceSnapshotWriter {
	if request.Payload.Kind != TerminalReportFail || (request.Payload.Reason != ExecutionTimeoutReason && request.Payload.Reason != RunTimeoutReason) ||
		f.owner.Binding().Run.Placement != "adhoc" {
		return nil
	}
	writer, _ := f.config.Provisioner.(WorkspaceSnapshotWriter)
	return writer
}

// snapshotBeforeDisposition is the one post-engine snapshot step. It runs
// before terminal admission closes ordinary effects and before retain can
// perform disposition. The named timer exposes this ordering in tests.
func (f *RunFinalizer) snapshotBeforeDisposition(ctx context.Context, drain terminalDrainSnapshot, writer WorkspaceSnapshotWriter) *SnapshotObservation {
	f.mu.Lock()
	ws := f.workspace
	f.mu.Unlock()
	if ws == nil || ws.ManagedIdentity == nil {
		return nil
	}
	if !snapshotDrainProven(drain) {
		return &SnapshotObservation{Status: SnapshotDrainUnproven}
	}
	permit := UncommittedSnapshotPermit{binding: f.owner.Binding(), workspace: ws, at: time.Now().UTC(), used: new(atomic.Bool)}
	const budget = 5 * time.Second
	bounded, stopBudget := context.WithTimeout(ctx, budget)
	defer stopBudget()
	source := execproc.TimeoutSourceFromContext(ctx, "uncommitted-snapshot")
	snapshotCtx, cancel := bounded, func() {}
	if source != nil {
		snapshotCtx, cancel = execproc.TimeoutContext(bounded, budget, source)
	}
	defer cancel()
	observation, err := writer.SnapshotUncommitted(snapshotCtx, ws, permit)
	if (err != nil || snapshotCtx.Err() != nil) && observation.Ref == nil && observation.Status == "" {
		observation.Status = SnapshotCaptureFailed
	}
	observation.DeadlineExceeded = observation.DeadlineExceeded ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(snapshotCtx.Err(), context.DeadlineExceeded)
	if observation.Ref == nil && observation.DeadlineExceeded && observation.Status != SnapshotPublicationUnconfirmed {
		observation.Status = SnapshotCaptureFailed
	}
	return &observation
}

func snapshotDrainProven(drain terminalDrainSnapshot) bool {
	if drain.unknown || drain.evidence.State != "proven_drained" {
		return false
	}
	started := false
	for _, scope := range drain.evidence.Evidence {
		if noStartEvidence(&scope) {
			continue
		}
		if !scope.Joined || !scope.DrainKnown || scope.NotStarted {
			return false
		}
		started = true
	}
	return started
}

// SnapshotObservation returns a detached copy of the finalizer's snapshot fact.
func (f *RunFinalizer) SnapshotObservation() *SnapshotObservation {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.snapshot == nil {
		return nil
	}
	out := *f.snapshot
	if out.Ref != nil {
		ref := *out.Ref
		out.Ref = &ref
	}
	return &out
}
