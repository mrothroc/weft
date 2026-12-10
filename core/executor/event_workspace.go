package executor

import (
	"context"
	"time"
)

type eventDisposition struct {
	Workspace *Workspace
	Value     string
}
type sinkProvisioner struct{ Provisioner }
type sinkDisposition struct{ session *RunEventSession }

func (s *sinkDisposition) RecordWorkspaceDisposition(ctx context.Context, ws *Workspace, value string) error {
	kind := "workspace_disposition"
	if value == WorktreeRecoveryUnsettled {
		kind = "recovery_hold"
	}
	_, err := s.session.emit(ctx, kind, eventDisposition{ws, value})
	return err
}

type sinkVerifiedProvisioner struct{ *sinkProvisioner }

func (*sinkVerifiedProvisioner) VerifiesTeardown() {}

type sinkRenewal struct{ WorkspaceRenewalRecorder }

// NewSinkProvisioner preserves physical execution/cleanup and original optional
// capabilities. The raw renewal recorder is never replaced by an inline Deliver.
func NewSinkProvisioner(session *RunEventSession, provider Provisioner) Provisioner {
	if managed, ok := provider.(LeaseWorkspaceProvisioner); ok {
		return NewSinkLeaseWorkspaceProvisioner(session, managed)
	}
	return newSinkProvisioner(session, provider)
}

// newSinkProvisioner projects the independent capabilities without recursing
// through the managed-scoping wrapper.
func newSinkProvisioner(session *RunEventSession, provider Provisioner) (result Provisioner) {
	defer func() {
		if reconciler, ok := provider.(WorkspaceResultReconciler); ok {
			result = PreserveWorkspaceResultReconciler(result, reconciler)
		}
		if writer, ok := provider.(WorkspaceSnapshotWriter); ok {
			result = PreserveWorkspaceSnapshotWriter(result, writer)
		}
	}()
	base := &sinkProvisioner{provider}
	disposition := &sinkDisposition{session}
	_, d := provider.(WorkspaceDispositionRecorder)
	_, v := provider.(TeardownVerifier)
	renewal, n := provider.(WorkspaceRenewalRecorder)
	raw := &sinkRenewal{renewal}
	switch {
	case d && v && n:
		return struct {
			*sinkVerifiedProvisioner
			*sinkDisposition
			*sinkRenewal
		}{&sinkVerifiedProvisioner{base}, disposition, raw}
	case d && v:
		return struct {
			*sinkVerifiedProvisioner
			*sinkDisposition
		}{&sinkVerifiedProvisioner{base}, disposition}
	case d && n:
		return struct {
			*sinkProvisioner
			*sinkDisposition
			*sinkRenewal
		}{base, disposition, raw}
	case v && n:
		return struct {
			*sinkVerifiedProvisioner
			*sinkRenewal
		}{&sinkVerifiedProvisioner{base}, raw}
	case d:
		return struct {
			*sinkProvisioner
			*sinkDisposition
		}{base, disposition}
	case v:
		return &sinkVerifiedProvisioner{base}
	case n:
		return struct {
			*sinkProvisioner
			*sinkRenewal
		}{base, raw}
	default:
		return base
	}
}

type sinkLeaseWorkspaceProvisioner struct {
	Provisioner
	TeardownVerifier
	WorkspaceDispositionRecorder
	WorkspaceRenewalRecorder
	original LeaseWorkspaceProvisioner
	session  *RunEventSession
}

// NewSinkLeaseWorkspaceProvisioner retains the managed scoping capability.
func NewSinkLeaseWorkspaceProvisioner(session *RunEventSession, p LeaseWorkspaceProvisioner) LeaseWorkspaceProvisioner {
	projected := newSinkProvisioner(session, p)
	result := &sinkLeaseWorkspaceProvisioner{projected, p, projected.(WorkspaceDispositionRecorder), p, p, session}
	var wrapped Provisioner = result
	if reconciler, ok := p.(WorkspaceResultReconciler); ok {
		wrapped = PreserveWorkspaceResultReconciler(wrapped, reconciler)
	}
	if writer, ok := p.(WorkspaceSnapshotWriter); ok {
		wrapped = PreserveWorkspaceSnapshotWriter(wrapped, writer)
	}
	return wrapped.(LeaseWorkspaceProvisioner)
}
func (s *sinkLeaseWorkspaceProvisioner) RequiresFleetPublication() bool {
	return RequiresFleetPublication(s.original)
}
func (s *sinkLeaseWorkspaceProvisioner) ReconcileFleetCheckpoint(ctx context.Context, cp *GateCheckpoint) (*Workspace, RunResult, error) {
	return ReconcileFleetCheckpoint(ctx, s.original, cp)
}
func (s *sinkLeaseWorkspaceProvisioner) ScopeManagedLease(ref LeaseRef, cadence time.Duration, anchor time.Time) (LeaseWorkspaceProvisioner, error) {
	p, err := s.original.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	return NewSinkLeaseWorkspaceProvisioner(s.session, p), nil
}
