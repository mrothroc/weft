package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/worker"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

// pluginWorkerCredentialBackend routes the worker data plane through the
// daemon plugin while keeping credential rotation host-owned. The plugin reads
// the pre-spawn WEFT_WORKER_CREDENTIAL for remote-provider calls; on an unauthorized worker_*
// response the host asks the plugin to rotate via worker_refresh, persists the
// returned credential through the injected Source, and retries the original
// operation once.
type pluginWorkerCredentialBackend struct {
	*pluginWorkerBackend

	credSource       workercred.Source
	expectedWorkerID string
	expectedScopeID  string
	mu               sync.Mutex
	epoch            atomic.Uint64
}

func newPluginWorkerCredentialBackend(router *plugin.ComponentRouter, credSource workercred.Source, expected workercred.Credential) (worker.TaskLeaser, executor.TaskSource, worker.WorkerLifecycle) {
	backend := &pluginWorkerCredentialBackend{
		credSource:       credSource,
		expectedWorkerID: expected.WorkerID,
		expectedScopeID:  expected.GetScope(),
	}
	backend.pluginWorkerBackend = &pluginWorkerBackend{
		router:      router,
		drainPolicy: capturedProcessDrainPolicy(router),
		routeFn:     backend.routeWithCredentialRefresh,
	}
	return backend, backend, backend
}

func (b *pluginWorkerCredentialBackend) routeWithCredentialRefresh(ctx context.Context, method string, params any, out any) error {
	capturedEpoch := b.epoch.Load()
	err := b.routeDirect(ctx, method, params, out)
	if !isPluginWorkerCredentialExpired(err) {
		return err
	}

	replay, bounded := ctx.Value(completeReplayKey{}).(*completeReplay)
	if bounded && !replay.claim(ctx) {
		return err
	}
	if err := b.refreshOnce(ctx, capturedEpoch); err != nil {
		return err
	}
	if bounded && ctx.Err() != nil {
		return completePreSendError(ctx)
	}
	return b.routeDirect(ctx, method, params, out)
}

func (b *pluginWorkerCredentialBackend) refreshOnce(ctx context.Context, capturedEpoch uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.epoch.Load() > capturedEpoch {
		return nil
	}
	if b.credSource == nil {
		return fmt.Errorf("worker credential refresh failed: credential source is not configured")
	}

	var out daemonproto.WorkerRefreshResult
	if err := b.routeDirect(ctx, daemonproto.MethodWorkerRefresh, daemonproto.WorkerRefreshParams{}, &out); err != nil {
		slog.Error("plugin worker credential refresh failed", "error", err)
		return fmt.Errorf("worker credential refresh failed (re-run `weft worker register`): %w", err)
	}
	if err := validateWorkerCredential(out.Credential); err != nil {
		return fmt.Errorf("worker credential refresh returned invalid credential: %w", err)
	}
	if err := b.validateRefreshedCredentialIdentity(out.Credential); err != nil {
		return fmt.Errorf("worker credential refresh identity mismatch: %w", err)
	}
	if err := b.credSource.Save(out.Credential); err != nil {
		return fmt.Errorf("save refreshed worker credential: %w", err)
	}
	b.epoch.Add(1)
	slog.Info("plugin worker credential refreshed", "worker_id", out.Credential.WorkerID)
	return nil
}

func (b *pluginWorkerCredentialBackend) validateRefreshedCredentialIdentity(credential workercred.Credential) error {
	if b.expectedWorkerID != "" && credential.WorkerID != b.expectedWorkerID {
		return fmt.Errorf("worker_id = %q, want %q", credential.WorkerID, b.expectedWorkerID)
	}
	if b.expectedScopeID != "" && credential.GetScope() != b.expectedScopeID {
		return fmt.Errorf("scope_id = %q, want %q", credential.GetScope(), b.expectedScopeID)
	}
	return nil
}

// isPluginWorkerCredentialExpired matches daemon worker auth-expiry signals
// that should trigger host-owned credential refresh. The remote daemon provider can classify a
// 401 as NOT_REGISTERED, and routeDirect may have already mapped that protocol
// error to executor.ErrNotRegistered before this gate sees it.
func isPluginWorkerCredentialExpired(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, executor.ErrNotRegistered) {
		return true
	}
	var pe *plugin.ProtocolError
	return errors.As(err, &pe) && (pe.Code == daemonproto.CodeUnauthorized || pe.Code == daemonproto.CodeNotRegistered)
}

var _ worker.TaskLeaser = (*pluginWorkerCredentialBackend)(nil)
var _ executor.TaskSource = (*pluginWorkerCredentialBackend)(nil)
var _ worker.WorkerLifecycle = (*pluginWorkerCredentialBackend)(nil)
var _ coreworker.LeaseLossReporter = (*pluginWorkerCredentialBackend)(nil)
var _ executor.OutputReporter = (*pluginWorkerCredentialBackend)(nil)
var _ executor.GateEvaluationRecorder = (*pluginWorkerCredentialBackend)(nil)
