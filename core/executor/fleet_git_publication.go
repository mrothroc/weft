package executor

import (
	"context"
	"errors"
	"os"
)

// FleetGitResultRef names a result published to a fleet result endpoint. It is
// set only after a create-only push and a matching read-back of the ref.
type FleetGitResultRef struct {
	RepositoryID     string `json:"repository_id"`
	ResultEndpointID string `json:"result_endpoint_id"`
	Ref              string `json:"ref"`
	HeadOID          string `json:"head_oid"`
	BaseOID          string `json:"base_oid"`
}

// FleetGitPublicationError is a definite publication failure: the result ref
// was not created by this run. It is reported once as an accepted Fail.
type FleetGitPublicationError struct{ Err *FleetGitError }

func (e *FleetGitPublicationError) Reason() string { return e.Err.Code + ": " + e.Err.Phase }
func (e *FleetGitPublicationError) Error() string  { return e.Reason() }
func (e *FleetGitPublicationError) Unwrap() error  { return e.Err }

// ErrFleetResultUnpublished marks a fleet worker's managed result that has no
// lease Git binding to publish with. It is always wrapped in
// WorkspaceResultRecoveryError: the result is retained, never completed.
var ErrFleetResultUnpublished = errors.New("fleet result has no lease Git binding to publish with")

// FleetPublicationRequirer is implemented by a provisioner whose managed
// results must be published over fleet Git before Complete. Wrappers forward it.
type FleetPublicationRequirer interface {
	RequiresFleetPublication() bool
}

// RequiresFleetPublication reports whether p allocates fleet workspaces.
func RequiresFleetPublication(p Provisioner) bool {
	r, ok := p.(FleetPublicationRequirer)
	return ok && r.RequiresFleetPublication()
}

func (p *managedWorktreeProvisioner) RequiresFleetPublication() bool { return p.fleet != nil }

type fleetGitPublication struct {
	adapter            *FleetGitAdapter
	run                RunBinding
	descriptor         FleetGitDescriptor
	resumedDrainProven bool
	resumed            bool
}

// PublishFleetResult publishes a captured managed result of a fleet
// allocation. Other workspaces are unchanged, except that a fleet provisioner
// refuses a managed result without its lease binding. A definite failure returns
// FleetGitPublicationError; a push the remote may have applied returns
// WorkspaceResultRecoveryError so the run is retained, never reported; a lost
// grant or cancellation is returned unchanged.
func PublishFleetResult(ctx context.Context, p Provisioner, ws *Workspace, result *RunResult) error {
	if ws == nil || ws.ManagedIdentity == nil {
		return nil
	}
	if ws.ManagedIdentity.fleet == nil {
		if RequiresFleetPublication(p) {
			_, recovered, err := ReconcileFleetCheckpoint(ctx, p, checkpointForFleetWorkspace(ws))
			if err != nil {
				return err
			}
			if recovered.FleetResult == nil {
				return fleetPublicationRecovery(ws, ErrFleetResultUnpublished)
			}
			result.FleetResult = recovered.FleetResult
		}
		return nil
	}
	f := ws.ManagedIdentity.fleet
	ref := result.WorkspaceResultRef
	if ref == nil || ref.BaseCommit != f.descriptor.BaseOID {
		return &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: errors.New("fleet result lacks a captured result at the leased base")}
	}
	lease := f.run.Lease
	intent := fleetPublicationIntent{
		Run: f.run, Descriptor: f.descriptor, EndpointDigest: f.adapter.endpointDigest(f.descriptor),
		HeadOID: ref.HeadCommit, BaseOID: ref.BaseCommit,
	}
	record, err := managedWorkspaceIdentity(ws, lease)
	if err != nil {
		return fleetPublicationRecovery(ws, err)
	}
	if record.FleetPublication != nil {
		_, recovered, err := f.adapter.reconcileResult(ctx, ws, record)
		if err == nil {
			result.FleetResult = recovered.FleetResult
		}
		return err
	}

	if err := editFleetPublication(ctx, ws, lease, nil, func(record *WorktreeRecord) {
		record.FleetPublication = &intent
	}); err != nil {
		return fleetPublicationRecovery(ws, err)
	}
	receipt := intent
	recordCreate := func(ctx context.Context) error {
		err := editFleetPublication(ctx, ws, lease, &intent, func(record *WorktreeRecord) {
			record.FleetPublication.CreateReceipt = true
		})
		if err == nil {
			receipt.CreateReceipt = true
		}
		return err
	}
	err = f.adapter.pushResult(ctx, f.run, f.descriptor, ws.RootDir, FleetGitPush{Ref: f.descriptor.ResultRef, HeadOID: ref.HeadCommit}, recordCreate)
	var typed *FleetGitError
	switch {
	case err == nil:
		declared, err := declareFleetResult(ctx, ws, &receipt)
		if err != nil {
			return fleetPublicationRecovery(ws, &FleetGitError{Code: FleetGitPushUnconfirmed, Phase: "verify", cause: err})
		}
		result.FleetResult = declared
		return nil
	case !errors.As(err, &typed):
		return err
	case typed.Code == FleetGitPushUnconfirmed:
		return fleetPublicationRecovery(ws, err)
	default:
		if writeErr := editFleetPublication(ctx, ws, lease, &intent, func(record *WorktreeRecord) {
			record.FleetPublication.Failure = &fleetPublicationFailure{Code: typed.Code, Phase: typed.Phase}
		}); writeErr != nil {
			return fleetPublicationRecovery(ws, &FleetGitError{Code: FleetGitPushUnconfirmed, Phase: typed.Phase, cause: errors.Join(err, writeErr)})
		}
		return &FleetGitPublicationError{Err: typed}
	}
}

func declareFleetResult(ctx context.Context, ws *Workspace, intent *fleetPublicationIntent) (*FleetGitResultRef, error) {
	declared := intent.result()
	err := editFleetPublication(ctx, ws, intent.Run.Lease, intent, func(record *WorktreeRecord) {
		record.FleetPublication.Declared = &declared
		record.FleetRetentionReason = ""
	})
	return &declared, err
}

// FleetCheckpointReconciler uses worker-local endpoint configuration to settle
// a persisted intent without a lease Git descriptor or another push.
type FleetCheckpointReconciler interface {
	ReconcileFleetCheckpoint(context.Context, *GateCheckpoint) (*Workspace, RunResult, error)
}

// ReconcileFleetCheckpoint returns no workspace or result when no intent exists.
func ReconcileFleetCheckpoint(ctx context.Context, p Provisioner, cp *GateCheckpoint) (*Workspace, RunResult, error) {
	if reconciler, ok := p.(FleetCheckpointReconciler); ok {
		return reconciler.ReconcileFleetCheckpoint(ctx, cp)
	}
	return nil, RunResult{}, nil
}

func (p *managedWorktreeProvisioner) ReconcileFleetCheckpoint(ctx context.Context, cp *GateCheckpoint) (*Workspace, RunResult, error) {
	if p.fleet == nil {
		return nil, RunResult{}, nil
	}
	if cp == nil {
		return nil, RunResult{}, &WorkspaceResultRecoveryError{Err: errors.New("fleet checkpoint is unavailable")}
	}
	record, err := checkpointWorktreeRecord(cp)
	if os.IsNotExist(err) {
		return nil, RunResult{}, nil
	}
	if err != nil {
		return nil, RunResult{}, &WorkspaceResultRecoveryError{RootDir: cp.WorkspacePath, Err: err}
	}
	intent := record.FleetPublication
	if intent == nil {
		return nil, RunResult{}, nil
	}
	ws := managedWorkspaceFromRecord(*record, intent.Run.Lease)
	if !pathInsideWorktree(p.baseDir, ws.RootDir) {
		return nil, RunResult{}, fleetPublicationRecovery(ws, errors.New("fleet checkpoint is outside the configured managed location"))
	}
	if binding, ok := LeaseBindingFromContext(ctx); ok && (!binding.Run.Equal(intent.Run) || binding.Lease != intent.Run.Lease || binding.TaskID != ws.TaskID) {
		return nil, RunResult{}, fleetPublicationRecovery(ws, errors.New("fleet publication does not match the admitted checkpoint"))
	}
	if err := CheckCheckpointExternalEffects(ctx, cp, true); err != nil {
		return nil, RunResult{}, err
	}
	return p.fleet.adapter.reconcileResult(ctx, ws, record)
}

func (a *FleetGitAdapter) reconcileResult(ctx context.Context, ws *Workspace, record *WorktreeRecord) (*Workspace, RunResult, error) {
	if record.FleetRetentionReason == fleetTerminalUnconfirmed {
		return nil, RunResult{}, fleetPublicationRecovery(ws, fleetTerminalUnconfirmed)
	}
	intent := record.FleetPublication
	if intent.TerminalConfirmed {
		reason := record.FleetRetentionReason
		if reason == "" {
			reason = fleetClearancePending
		}
		return nil, RunResult{}, fleetPublicationRecovery(ws, reason)
	}
	ws.ManagedIdentity.fleet = &fleetGitPublication{
		adapter: a, run: intent.Run, descriptor: intent.Descriptor, resumed: true, resumedDrainProven: intent.DrainProven,
	}
	ctx = context.WithValue(ctx, fleetWorktreeGitKey{}, a)
	ref, err := CaptureWorkspaceResult(ctx, ws, intent.Run.Lease)
	if err != nil {
		return nil, RunResult{}, err
	}
	if ref == nil || ref.HeadCommit != intent.HeadOID || ref.BaseCommit != intent.BaseOID {
		return nil, RunResult{}, fleetPublicationRecovery(ws, errors.New("fleet checkpoint no longer matches the captured result"))
	}
	head, err := a.readResult(ctx, *intent)
	if lost := fleetGitAuthority(ctx); lost != nil {
		return nil, RunResult{}, lost
	}
	if err == nil && head == "" && intent.Failure != nil {
		failure := intent.Failure
		return ws, RunResult{}, &FleetGitPublicationError{Err: &FleetGitError{Code: failure.Code, Phase: failure.Phase}}
	}
	if err == nil && head == intent.HeadOID && intent.CreateReceipt {
		if intent.Declared != nil {
			return ws, RunResult{WorkspaceResultRef: ref, FleetResult: intent.Declared}, nil
		}
		declared, err := declareFleetResult(ctx, ws, intent)
		if err == nil {
			return ws, RunResult{WorkspaceResultRef: ref, FleetResult: declared}, nil
		}
		return nil, RunResult{}, fleetPublicationRecovery(ws, &FleetGitError{Code: FleetGitPushUnconfirmed, Phase: "verify", cause: err})
	}
	writeErr := editFleetPublication(ctx, ws, intent.Run.Lease, intent, func(record *WorktreeRecord) {
		record.FleetRetentionReason = fleetPublicationUnconfirmed
		if drain := AttemptDrainFromContext(ctx).terminalSnapshot(); drain.active && drain.evidence.State != "proven_drained" {
			record.FleetPublication.DrainProven = false
		}
	})
	return nil, RunResult{}, fleetPublicationRecovery(ws, &FleetGitError{Code: FleetGitPushUnconfirmed, Phase: "verify", cause: errors.Join(err, writeErr)})
}
