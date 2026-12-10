package weftlocal

import (
	"context"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (l *lazyStore) dispatchLifecyclePort() (storage.DispatchLifecycleStore, error) {
	s, err := l.resolve()
	if err != nil {
		return nil, err
	}
	p, ok := s.(storage.DispatchLifecycleStore)
	if !ok {
		return nil, &storage.UnsupportedCapabilityError{Capability: "dispatch_lifecycle"}
	}
	return p, nil
}
func (l *lazyStore) OpenDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, error) {
	port, err := l.dispatchLifecyclePort()
	if err != nil {
		return daemonproto.DispatchLifecycleOpenResult{}, err
	}
	return port.OpenDispatchLifecycle(ctx, p)
}
func (l *lazyStore) ReadDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchLifecycleReadResult, error) {
	port, err := l.dispatchLifecyclePort()
	if err != nil {
		return daemonproto.DispatchLifecycleReadResult{}, err
	}
	return port.ReadDispatchLifecycle(ctx, p)
}
func (l *lazyStore) ApplyDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams, mutate func(storage.Store) error) (daemonproto.DispatchLifecycleApplyResult, error) {
	port, err := l.dispatchLifecyclePort()
	if err != nil {
		return daemonproto.DispatchLifecycleApplyResult{}, err
	}
	return port.ApplyDispatchLifecycle(ctx, p, mutate)
}
func (l *lazyStore) ValidateDispatchSessionExecution(ctx context.Context, id, task, root string, metadata map[string]string) error {
	s, err := l.resolveContext(ctx)
	if err != nil {
		return err
	}
	p, ok := s.(storage.DispatchSessionExecutionValidator)
	if !ok {
		return &storage.UnsupportedCapabilityError{Capability: "dispatch_session_execution"}
	}
	return p.ValidateDispatchSessionExecution(ctx, id, task, root, metadata)
}
