package weftlocal

import (
	"context"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (l *lazyStore) TransferSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchTransferParams, now func() time.Time, release func(storage.Store) error) (daemonproto.SchedulerDispatchTransferResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return daemonproto.SchedulerDispatchTransferResult{}, err
	}
	port, ok := s.(storage.SchedulerDispatchStore)
	if !ok {
		return daemonproto.SchedulerDispatchTransferResult{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_dispatch"}
	}
	return port.TransferSchedulerDispatch(ctx, p, now, release)
}

func (l *lazyStore) ReconcileSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams, now func() time.Time, release storage.SchedulerDispatchRelease) (daemonproto.SchedulerDispatchReconcileResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return daemonproto.SchedulerDispatchReconcileResult{}, err
	}
	port, ok := s.(storage.SchedulerDispatchStore)
	if !ok {
		return daemonproto.SchedulerDispatchReconcileResult{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_dispatch"}
	}
	return port.ReconcileSchedulerDispatch(ctx, p, now, release)
}

func (l *lazyStore) CancelSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchCancelParams, now func() time.Time, mutate func(storage.Store) error) (daemonproto.SchedulerDispatchCancelResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return daemonproto.SchedulerDispatchCancelResult{}, err
	}
	port, ok := s.(storage.SchedulerDispatchStore)
	if !ok {
		return daemonproto.SchedulerDispatchCancelResult{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_dispatch"}
	}
	return port.CancelSchedulerDispatch(ctx, p, now, mutate)
}

func (l *lazyStore) SchedulerDispatchContract(ctx context.Context) (daemonproto.SchedulerDispatchContractResult, error) {
	s, err := l.resolveContext(ctx)
	if err != nil {
		return daemonproto.SchedulerDispatchContractResult{}, err
	}
	port, ok := s.(storage.SchedulerDispatchStore)
	if !ok {
		return daemonproto.SchedulerDispatchContractResult{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_dispatch"}
	}
	return port.SchedulerDispatchContract(ctx)
}

func (l *lazyStore) WithSchedulerPolicy(ctx context.Context, p daemonproto.SchedulerDispatchSelection, now func() time.Time, read func(storage.Store, *model.Task) error) error {
	s, err := l.resolveContext(ctx)
	if err != nil {
		return err
	}
	port, ok := s.(storage.SchedulerDispatchPolicyStore)
	if !ok {
		return &storage.UnsupportedCapabilityError{Capability: "scheduler_dispatch_policy"}
	}
	return port.WithSchedulerPolicy(ctx, p, now, read)
}
