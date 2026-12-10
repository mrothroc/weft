package sqlite

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (s *DecisionContextStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.SQLiteStore.WithTx(ctx, func(store storage.Store) error { store.(*txStore).decisionMode = true; return fn(store) })
}
func (s *DecisionContextStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.SQLiteStore.WithReadTx(ctx, func(store storage.Store) error { store.(*txStore).decisionMode = true; return fn(store) })
}
func (s *DecisionContextStore) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.SQLiteStore.WithOptimisticTx(ctx, func(store storage.Store) error { store.(*txStore).decisionMode = true; return fn(store) })
}
func (s *DecisionContextStore) ReserveDispatchSession(ctx context.Context, p daemonproto.WorkSessionReserveParams) (out daemonproto.WorkSessionReserveResult, err error) {
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).ReserveDispatchSession(ctx, p)
		return e
	})
	return out, err
}
func (s *DecisionContextStore) ReleaseDispatchSession(ctx context.Context, p daemonproto.WorkSessionReleaseParams) (out daemonproto.WorkSessionReleaseResult, err error) {
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).ReleaseDispatchSession(ctx, p)
		return e
	})
	return out, err
}
func (s *DecisionContextStore) OpenDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleOpenParams) (out daemonproto.DispatchLifecycleOpenResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeDispatchLifecycleOpenParams(raw)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).openDispatchLifecycle(ctx, p)
		return e
	})
	return out, err
}
func (s *DecisionContextStore) ApplyDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams, mutate func(storage.Store) error) (out daemonproto.DispatchLifecycleApplyResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeDispatchLifecycleApplyParams(raw)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).applyDispatchLifecycle(ctx, p, mutate)
		return e
	})
	return out, err
}

var _ storage.DispatchAdmissionStore = (*DecisionContextStore)(nil)

func (s *DecisionContextStore) SubmitDispatch(ctx context.Context, raw json.RawMessage, checks ...storage.DispatchAdmissionPolicy) (out hostproto.EnqueueResult, err error) {
	p, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).acceptDispatch(ctx, p, QueueTaskRecord{}, checks...)
		return e
	})
	return out, err
}
func (s *DecisionContextStore) AcceptDispatch(ctx context.Context, raw, payload json.RawMessage) (out hostproto.EnqueueResult, err error) {
	p, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return out, err
	}
	task, err := prepareDispatchAdmission(p, payload)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).acceptDispatch(ctx, p, task)
		return e
	})
	return out, err
}
