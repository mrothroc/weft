package executor

import (
	"context"
	"errors"
)

type fleetDispositionKey struct{}

type fleetDisposition struct {
	reason            FleetRetentionReason
	drainProven       bool
	terminalConfirmed bool
}

func (f *RunFinalizer) fleetDrainProven(ws *Workspace) bool {
	drain := f.processDrain.terminalSnapshot()
	fleet := ws.ManagedIdentity.fleet
	proven := drain.evidence.State == "proven_drained"
	if fleet.resumed {
		return fleet.resumedDrainProven && (!drain.active || proven)
	}
	return proven
}

func (f *RunFinalizer) retainFleet(ctx context.Context, ws *Workspace, reason FleetRetentionReason) error {
	ctx = context.WithValue(ctx, fleetDispositionKey{}, fleetDisposition{
		reason: reason, drainProven: f.fleetDrainProven(ws), terminalConfirmed: f.owner.Confirmed(),
	})
	return f.config.Recovery.Hold(ctx, f.config.Provisioner, ws)
}

func isFleetWorkspace(ws *Workspace) bool {
	return ws != nil && ws.ManagedIdentity != nil && ws.ManagedIdentity.fleet != nil
}

// fleetCleanupReady checks the durable outcome before deleting the checkpoint.
// Only a confirmed declared output or a definite infrastructure failure with a
// captured result is disposable on this path.
func (f *RunFinalizer) fleetCleanupReady(ws *Workspace) error {
	record, err := managedWorkspaceIdentity(ws, ws.ManagedIdentity.Lease)
	if err != nil {
		return err
	}
	r := record.FleetPublication
	if r == nil {
		return errors.New("fleet publication outcome is unavailable")
	}
	f.mu.Lock()
	payload := f.prepared.Payload
	f.mu.Unlock()
	switch payload.Kind {
	case TerminalReportComplete:
		if r.Declared != nil && payload.Result.FleetResult != nil && *r.Declared == *payload.Result.FleetResult {
			return nil
		}
	case TerminalReportFail:
		if r.Failure != nil && payload.Reason == r.Failure.Code+": "+r.Failure.Phase {
			return nil
		}
	}
	return errors.New("confirmed terminal does not match the recorded fleet publication")
}

type fleetCleanupKey struct{}

// The record holds evidence of clearance. Only a finalizer with the current
// terminal receipt and drain proof supplies this acquisition authorization.
func fleetCleanupAllowed(ctx context.Context, record *WorktreeRecord) bool {
	if record.FleetPublication == nil && record.FleetRetentionReason == "" {
		return true
	}
	ref, ok := ctx.Value(fleetCleanupKey{}).(LeaseRef)
	recorded, bound := record.LeaseReference()
	return ok && bound && ref == recorded && record.RecoveryDisposition == WorktreeCleanupReady &&
		record.FleetRetentionReason == "" && record.FleetPublication != nil &&
		record.FleetPublication.DrainProven && record.FleetPublication.TerminalConfirmed &&
		(record.FleetPublication.Declared != nil || record.FleetPublication.Failure != nil)
}
