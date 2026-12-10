package executor

import (
	"context"
	"errors"
	"time"
)

// WorkspaceDispositionRecorder persists recovery evidence, not deletion
// authority. Implementations must leave the root intact if a write fails.
type WorkspaceDispositionRecorder interface {
	RecordWorkspaceDisposition(context.Context, *Workspace, string) error
}

// WorkspaceRecoveryState tracks acknowledgments for one runner invocation.
// An explicit hold cannot be weakened by another outcome in that invocation.
type WorkspaceRecoveryState struct{ checkpointCleared, terminalConfirmed, held, inspection bool }

func NewWorkspaceRecoveryState(hasCheckpoints bool) *WorkspaceRecoveryState {
	return &WorkspaceRecoveryState{checkpointCleared: !hasCheckpoints}
}

// Nil state has no confirmed recovery evidence: mutations are no-ops, holds
// record unsettled evidence, and recorded workspaces are never cleanup-ready.
func (s *WorkspaceRecoveryState) CheckpointPending() {
	if s != nil {
		s.checkpointCleared = false
	}
}
func (s *WorkspaceRecoveryState) CheckpointRemoved(confirmed bool) {
	if s != nil {
		s.checkpointCleared = confirmed
	}
}
func (s *WorkspaceRecoveryState) TerminalConfirmed() {
	if s != nil {
		s.terminalConfirmed = true
	}
}

func NotifyWorkspaceDisposition(ctx context.Context, p Provisioner, ws *Workspace, value string) error {
	if ws == nil || ws.RootDir == "" {
		return nil
	}
	recorder, ok := p.(WorkspaceDispositionRecorder)
	if !ok {
		return nil
	}
	// A late loss blocks evidence writes, but must not replace an already
	// acknowledged terminal outcome. The durable default remains unsettled.
	if LeaseLossFromContext(ctx) != nil {
		return nil
	}
	if err := recorder.RecordWorkspaceDisposition(ctx, ws, value); err != nil {
		return &GateEvaluationRecoveryError{Err: errors.Join(errors.New("workspace recovery disposition write failed"), err)}
	}
	return nil
}
func (s *WorkspaceRecoveryState) Hold(ctx context.Context, p Provisioner, ws *Workspace) error {
	if s != nil {
		s.held = true
	}
	return NotifyWorkspaceDisposition(ctx, p, ws, WorktreeRecoveryUnsettled)
}
func (s *WorkspaceRecoveryState) PreserveInspection(ctx context.Context, p Provisioner, ws *Workspace) error {
	if s != nil {
		s.inspection = true
	}
	value := WorktreeRecoveryUnsettled
	if s != nil && s.terminalConfirmed && s.checkpointCleared && !s.held {
		value = WorktreeInspectionOnly
	}
	return NotifyWorkspaceDisposition(ctx, p, ws, value)
}
func (s *WorkspaceRecoveryState) PrepareCleanup(ctx context.Context, p Provisioner, ws *Workspace) (bool, error) {
	if s != nil && s.held {
		return false, s.Hold(ctx, p, ws)
	}
	if _, ok := p.(WorkspaceDispositionRecorder); !ok {
		return true, nil
	}
	if s != nil && s.inspection {
		return false, s.PreserveInspection(ctx, p, ws)
	}
	if s == nil || !s.terminalConfirmed || !s.checkpointCleared || s.held {
		return false, s.Hold(ctx, p, ws)
	}
	return true, NotifyWorkspaceDisposition(ctx, p, ws, WorktreeCleanupReady)
}

// LeaseWorkspaceProvisioner creates an acquisition-specific configuration.
// ScopeManagedLease consumes existing admission activity and never renews.
type LeaseWorkspaceProvisioner interface {
	Provisioner
	TeardownVerifier
	WorkspaceRenewalRecorder
	WorkspaceDispositionRecorder
	ScopeManagedLease(LeaseRef, time.Duration, time.Time) (LeaseWorkspaceProvisioner, error)
}

// InspectionConfirmed records an acknowledged inspection escalation. Normal
// terminal confirmation cannot resolve it; that decision belongs to its store.
func (s *WorkspaceRecoveryState) InspectionConfirmed() {
	if s != nil {
		s.terminalConfirmed = true
		s.inspection = true
	}
}
