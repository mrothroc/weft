package worker

import (
	"context"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
)

func guardCheckpoints(store executor.CheckpointStore, handle *LeaseHandle) executor.CheckpointStore {
	return executor.PreserveInvocationScope(guardedCheckpoints{store, handle}, store)
}

type guardedCheckpoints struct {
	store  executor.CheckpointStore
	handle *LeaseHandle
}

func (s guardedCheckpoints) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	if cp.TaskID != s.handle.binding.TaskID || cp.LeaseToken != s.handle.binding.Lease.Token || cp.ExecutionID != s.handle.binding.ExecutionID {
		return errors.New("checkpoint identity does not match execution")
	}
	return s.handle.ordinary(ctx, func(ctx context.Context) error { return s.store.SaveCheckpoint(ctx, cp) })
}
func (s guardedCheckpoints) DeleteCheckpoint(ctx context.Context, id string) error {
	if loss := s.handle.LossError(); loss != nil {
		return loss
	}
	if id != s.handle.binding.TaskID || !s.handle.CanCleanup() {
		return errors.New("checkpoint terminal delivery unconfirmed")
	}
	return s.store.DeleteCheckpoint(executor.WithLeaseBinding(ctx, s.handle.binding), id)
}
func (s guardedCheckpoints) LoadCheckpoint(ctx context.Context, id string) (*executor.GateCheckpoint, error) {
	return s.store.LoadCheckpoint(ctx, id)
}
func (s guardedCheckpoints) ListCheckpoints(ctx context.Context) ([]executor.GateCheckpoint, error) {
	return s.store.ListCheckpoints(ctx)
}

type guardedProvisioner struct {
	provider executor.Provisioner
	handle   *LeaseHandle
}

func (p *guardedProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (ws *executor.Workspace, err error) {
	err = p.handle.ordinary(ctx, func(ctx context.Context) error { ws, err = p.provider.Provision(ctx, opts); return err })
	return ws, err
}
func (p *guardedProvisioner) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	if err := p.handle.LossError(); err != nil {
		return err
	}
	return p.provider.Cleanup(executor.WithLeaseBinding(ctx, p.handle.binding), ws)
}

type guardedVerifiedProvisioner struct{ *guardedProvisioner }

func (p *guardedVerifiedProvisioner) VerifiesTeardown() {}

type guardedDispositionProvisioner struct {
	*guardedProvisioner
	recorder executor.WorkspaceDispositionRecorder
}

func (p *guardedDispositionProvisioner) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	if err := p.handle.LossError(); err != nil {
		return err
	}
	return p.recorder.RecordWorkspaceDisposition(executor.WithLeaseBinding(ctx, p.handle.binding), ws, value)
}

type guardedVerifiedDispositionProvisioner struct{ *guardedDispositionProvisioner }

func (*guardedVerifiedDispositionProvisioner) VerifiesTeardown() {}

func guardProvisionerBase(provider executor.Provisioner, handle *LeaseHandle) executor.Provisioner {
	base := &guardedProvisioner{provider: provider, handle: handle}
	_, verified := provider.(executor.TeardownVerifier)
	if recorder, ok := provider.(executor.WorkspaceDispositionRecorder); ok {
		wrapped := &guardedDispositionProvisioner{base, recorder}
		if verified {
			return &guardedVerifiedDispositionProvisioner{wrapped}
		}
		return wrapped
	}
	if verified {
		return &guardedVerifiedProvisioner{base}
	}
	return base
}

type guardedWorkspaceDehydrator struct {
	provider executor.WorkspaceDehydrator
	handle   *LeaseHandle
}

func (d guardedWorkspaceDehydrator) Dehydrate(ctx context.Context, id, path string) (uri string, err error) {
	err = d.handle.ordinary(ctx, func(ctx context.Context) error { uri, err = d.provider.Dehydrate(ctx, id, path); return err })
	return
}

type guardedWorkspaceRehydrator struct {
	provider executor.WorkspaceRehydrator
	handle   *LeaseHandle
}

func (d guardedWorkspaceRehydrator) Rehydrate(ctx context.Context, uri, id string) (path string, err error) {
	err = d.handle.ordinary(ctx, func(ctx context.Context) error { path, err = d.provider.Rehydrate(ctx, uri, id); return err })
	return
}

type guardedDehydrator struct {
	provider executor.Dehydrator
	handle   *LeaseHandle
}

func (d guardedDehydrator) Dehydrate(ctx context.Context, ws *executor.Workspace, state executor.DehydrationContext) (payload *executor.DehydrationPayload, err error) {
	err = d.handle.ordinary(ctx, func(ctx context.Context) error { payload, err = d.provider.Dehydrate(ctx, ws, state); return err })
	return
}

type guardedTaskLocker struct {
	locker TaskLocker
	handle *LeaseHandle
}

func (l guardedTaskLocker) LockTask(ctx context.Context, id, owner string) error {
	return l.handle.ordinary(ctx, func(ctx context.Context) error { return l.locker.LockTask(ctx, id, owner) })
}
func (l guardedTaskLocker) UnlockTask(ctx context.Context, id, owner string) error {
	if loss := l.handle.LossError(); loss != nil {
		return loss
	}
	return l.locker.UnlockTask(executor.WithLeaseBinding(ctx, l.handle.binding), id, owner)
}

type guardedRenewalProvisioner struct {
	executor.Provisioner
	recorder executor.WorkspaceRenewalRecorder
	handle   *LeaseHandle
}

func (p *guardedRenewalProvisioner) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, anchor time.Time) error {
	return p.handle.ordinary(ctx, func(ctx context.Context) error { return p.recorder.RecordWorkspaceRenewal(ctx, ws, ref, anchor) })
}

type guardedRenewalDispositionProvisioner struct {
	*guardedRenewalProvisioner
	executor.WorkspaceDispositionRecorder
}
type guardedRenewalVerifiedProvisioner struct{ *guardedRenewalProvisioner }

func (*guardedRenewalVerifiedProvisioner) VerifiesTeardown() {}

type guardedRenewalVerifiedDispositionProvisioner struct {
	*guardedRenewalDispositionProvisioner
}

func (*guardedRenewalVerifiedDispositionProvisioner) VerifiesTeardown() {}
func guardProvisioner(provider executor.Provisioner, handle *LeaseHandle) (result executor.Provisioner) {
	defer func() {
		if reconciler, ok := provider.(executor.WorkspaceResultReconciler); ok {
			result = executor.PreserveWorkspaceResultReconciler(result, &guardedResultReconciler{reconciler, handle})
		}
		if writer, ok := provider.(executor.WorkspaceSnapshotWriter); ok {
			result = executor.PreserveWorkspaceSnapshotWriter(result, guardedSnapshotWriter{writer, handle})
		}
	}()
	base := guardProvisionerBase(provider, handle)
	recorder, ok := provider.(executor.WorkspaceRenewalRecorder)
	if !ok {
		return base
	}
	wrapped := &guardedRenewalProvisioner{base, recorder, handle}
	disposition, hasDisposition := base.(executor.WorkspaceDispositionRecorder)
	_, verified := base.(executor.TeardownVerifier)
	if hasDisposition {
		d := &guardedRenewalDispositionProvisioner{wrapped, disposition}
		if verified {
			return &guardedRenewalVerifiedDispositionProvisioner{d}
		}
		return d
	}
	if verified {
		return &guardedRenewalVerifiedProvisioner{wrapped}
	}
	return wrapped
}

type guardedResultReconciler struct {
	reconciler executor.WorkspaceResultReconciler
	handle     *LeaseHandle
}

func (p *guardedResultReconciler) ReconcileWorkspaceResult(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) error {
	return p.handle.ordinary(ctx, func(ctx context.Context) error { return p.reconciler.ReconcileWorkspaceResult(ctx, ws, ref) })
}

type guardedSnapshotWriter struct {
	writer executor.WorkspaceSnapshotWriter
	handle *LeaseHandle
}

func (p guardedSnapshotWriter) SnapshotUncommitted(ctx context.Context, ws *executor.Workspace, permit executor.UncommittedSnapshotPermit) (observation executor.SnapshotObservation, err error) {
	err = p.handle.ordinary(ctx, func(ctx context.Context) error {
		var writeErr error
		observation, writeErr = p.writer.SnapshotUncommitted(ctx, ws, permit)
		return writeErr
	})
	return observation, err
}
