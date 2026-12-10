package weftlocal

import (
	"context"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (l *lazyStore) WithSchedulerDiagnostic(ctx context.Context, a daemonproto.SchedulerAcquisition, now func() time.Time, fn func(storage.Store) error) error {
	p, err := l.schedulerLifecyclePort()
	if err != nil {
		return err
	}
	return p.WithSchedulerDiagnostic(ctx, a, now, fn)
}

func (l *lazyStore) RecoverSchedulerTask(ctx context.Context, id string, now func() time.Time, release func(storage.Store) error) (bool, error) {
	p, err := l.schedulerLifecyclePort()
	if err != nil {
		return false, err
	}
	return p.RecoverSchedulerTask(ctx, id, now, release)
}
func (l *lazyStore) SchedulerRecoveryCandidates(ctx context.Context, now time.Time) ([]daemonproto.SchedulerAcquisition, error) {
	p, err := l.schedulerLifecyclePort()
	if err != nil {
		return nil, err
	}
	return p.SchedulerRecoveryCandidates(ctx, now)
}

func (l *lazyStore) schedulerLifecyclePort() (storage.SchedulerLifecycleStore, error) {
	s, err := l.resolve()
	if err != nil {
		return nil, err
	}
	p, ok := s.(storage.SchedulerLifecycleStore)
	if !ok {
		return nil, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
	}
	return p, nil
}
func (l *lazyStore) SchedulerLifecycleContract(ctx context.Context) (daemonproto.SchedulerLifecycleContractResult, error) {
	p, err := l.schedulerLifecyclePort()
	if err != nil {
		return daemonproto.SchedulerLifecycleContractResult{}, err
	}
	return p.SchedulerLifecycleContract(ctx)
}
func (l *lazyStore) GrantSchedulerAcquisition(ctx context.Context, task, root, actor string, ttl time.Duration, now func() time.Time, claim func(storage.Store) error) (daemonproto.SchedulerAcquisition, time.Time, error) {
	p, err := l.schedulerLifecyclePort()
	if err != nil {
		return daemonproto.SchedulerAcquisition{}, time.Time{}, err
	}
	return p.GrantSchedulerAcquisition(ctx, task, root, actor, ttl, now, claim)
}
func (l *lazyStore) ApplySchedulerLifecycle(ctx context.Context, params daemonproto.SchedulerLifecycleApplyParams, now func() time.Time, mutate func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error) (daemonproto.SchedulerLifecycleApplyResult, error) {
	p, err := l.schedulerLifecyclePort()
	if err != nil {
		return daemonproto.SchedulerLifecycleApplyResult{}, err
	}
	return p.ApplySchedulerLifecycle(ctx, params, now, mutate)
}
func (l *lazyStore) UpdateSchedulerAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, operation string, by time.Duration, now func() time.Time, release func(storage.Store) error) (time.Time, error) {
	p, err := l.schedulerLifecyclePort()
	if err != nil {
		return time.Time{}, err
	}
	return p.UpdateSchedulerAcquisition(ctx, a, operation, by, now, release)
}
func (l *lazyStore) WithTaskLifecycleAdmission(ctx context.Context, id, operation string, fn func(storage.Store) error) error {
	s, err := l.resolveContext(ctx)
	if err != nil {
		return err
	}
	p, ok := s.(storage.TaskLifecycleAdmissionStore)
	if !ok {
		return &storage.UnsupportedCapabilityError{Capability: "task_lifecycle_admission"}
	}
	return p.WithTaskLifecycleAdmission(ctx, id, operation, fn)
}

func (l *lazyStore) ResolveSchedulerLease(ctx context.Context, request daemonproto.SchedulerLeaseParams, actor string, ttl time.Duration, now func() time.Time, selectWork func(storage.Store) (daemonproto.WorkItem, error), claim func(storage.Store, daemonproto.WorkItem) error) (daemonproto.SchedulerLeaseResult, error) {
	port, err := l.schedulerLifecyclePort()
	if err != nil {
		return daemonproto.SchedulerLeaseResult{}, err
	}
	return port.ResolveSchedulerLease(ctx, request, actor, ttl, now, selectWork, claim)
}
func (l *lazyStore) PublishSchedulerLeasePayload(ctx context.Context, request daemonproto.SchedulerLeaseParams, lease daemonproto.SchedulerWorkLease, now func() time.Time) (daemonproto.SchedulerLeaseResult, error) {
	port, err := l.schedulerLifecyclePort()
	if err != nil {
		return daemonproto.SchedulerLeaseResult{}, err
	}
	return port.PublishSchedulerLeasePayload(ctx, request, lease, now)
}
