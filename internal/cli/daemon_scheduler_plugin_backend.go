package cli

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/plugin"
)

// The scheduler protocol wire contract (scheduler_* method names + the
// param/result structs) is the shared declaration in
// core/plugin/daemonproto — imported by this driver AND the plugin
// handlers (plugins/weft-local/pluginserver/bridge_daemon_scheduler.go) so
// the two sides cannot drift.

// pluginSchedulerBackend is the host-side NEUTRAL driver for the SDLC scheduler.
// It implements the neutral daemon.Queue and daemon.ScopeProvider interfaces by
// routing scheduler_* requests to the plugin subprocess over the "daemon"
// stdio component. Its method signatures reference only neutral types
// (daemon.*) — no plugins/weft-local import — so T2 can swap the in-process
// SDLCQueueProvider / SDLCScopeProvider composition in daemon_runtime.go for
// this client with no domain leakage into the host.
//
// It mirrors the worker-mode pluginWorkerBackend (daemon_worker_plugin_backend.go).
//
// Scope semantics: daemon.ScopeProvider.CurrentScope() is a synchronous,
// error-free read. The wire call can fail, so CurrentScope returns the frontier
// cached from the most recent Recompute (which DOES return an error). Callers
// MUST call Recompute before relying on CurrentScope; the producer loop does
// this at startup (step 2). This matches the in-process reevaluator contract,
// where CurrentFrontier is a pure read of the last Recompute result.
type pluginSchedulerBackend struct {
	router *plugin.ComponentRouter

	mu             sync.Mutex
	cachedFrontier []string
	acquisitions   map[string]daemonproto.SchedulerAcquisition
}

// newPluginSchedulerBackend constructs the scheduler driver. The returned value
// satisfies both daemon.Queue and daemon.ScopeProvider; T2 passes it into both
// ProducerDeps.Backend and ProducerDeps.Scope.
func newPluginSchedulerBackend(router *plugin.ComponentRouter) *pluginSchedulerBackend {
	return &pluginSchedulerBackend{router: router, acquisitions: make(map[string]daemonproto.SchedulerAcquisition)}
}

// --- daemon.Queue ---

func (b *pluginSchedulerBackend) Lease(ctx context.Context, window daemon.FrontierWindow) (daemon.WorkLease, error) {
	var contract daemonproto.SchedulerLifecycleContractResult
	if err := b.route(ctx, daemonproto.MethodSchedulerLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1}, &contract); err != nil {
		return daemon.WorkLease{}, err
	}
	var out daemonproto.SchedulerWorkLease
	if err := b.route(ctx, daemonproto.MethodSchedulerLease, daemonproto.SchedulerLeaseParams{Version: 1, Window: hostproto.FrontierWindowToWire(window)}, &out); err != nil {
		return daemon.WorkLease{}, err
	}
	if out.Acquisition.ProviderNamespace != contract.ProviderNamespace {
		return daemon.WorkLease{}, daemonproto.ErrorWithKind("CONFLICT", "scheduler namespace changed", daemonproto.ErrorKindLifecycleNamespace)
	}
	b.mu.Lock()
	if prior, ok := b.acquisitions[out.LeaseToken]; ok && prior != out.Acquisition {
		b.mu.Unlock()
		return daemon.WorkLease{}, daemonproto.ErrorWithKind("CONFLICT", "scheduler token was reused", daemonproto.ErrorKindLifecycleFenced)
	}
	if b.acquisitions == nil {
		b.acquisitions = make(map[string]daemonproto.SchedulerAcquisition)
	}
	b.acquisitions[out.LeaseToken] = out.Acquisition
	b.mu.Unlock()
	return hostproto.SchedulerWorkLeaseFromWire(out), nil
}

func (b *pluginSchedulerBackend) Ack(ctx context.Context, leaseToken string) error {
	a, err := b.acquisition(ctx, leaseToken)
	if err != nil {
		return err
	}
	err = b.route(ctx, daemonproto.MethodSchedulerAck, daemonproto.SchedulerLeaseTokenParams{Version: 1, Acquisition: a}, nil)
	if err == nil {
		b.forget(a)
	}
	return err
}

func (b *pluginSchedulerBackend) Fail(ctx context.Context, leaseToken, reason string) error {
	a, err := b.acquisition(ctx, leaseToken)
	if err != nil {
		return err
	}
	err = newPluginLifecycleBackend(b.router).applySchedulerCommand(ctx, a, daemonproto.SchedulerLifecycleCommand{Kind: "fail", Reason: &reason}, nil)
	if err == nil {
		b.forget(a)
	}
	return err
}

func (b *pluginSchedulerBackend) Nack(ctx context.Context, leaseToken, reason string) error {
	a, err := b.acquisition(ctx, leaseToken)
	if err != nil {
		return err
	}
	err = b.route(ctx, daemonproto.MethodSchedulerNack, daemonproto.SchedulerNackParams{Version: 1, Acquisition: a, Reason: reason}, nil)
	if err == nil {
		b.forget(a)
	}
	return err
}

func (b *pluginSchedulerBackend) Extend(ctx context.Context, leaseToken string, by time.Duration) (time.Time, error) {
	var out daemonproto.SchedulerExtendResult
	a, err := b.acquisition(ctx, leaseToken)
	if err != nil {
		return time.Time{}, err
	}
	if err := b.route(ctx, daemonproto.MethodSchedulerExtend, daemonproto.SchedulerExtendParams{Version: 1, Acquisition: a, By: by}, &out); err != nil {
		return time.Time{}, err
	}
	return out.ExpiresAt, nil
}

// RecordGateEvaluation is the host-side client for the scheduler path's
// gate-evaluation audit write. It routes scheduler_gate_evaluation to the
// plugin, where the scheduler backend records under the same identity it
// stamps the claim with — see bridge_daemon_scheduler.go handleGateEvaluation.
// Satisfying executor.GateEvaluationRecorder is what lets the gated pipeline's
// RunnerRuntime record a disposition instead of returning a typed recovery
// error (ADR 0012).
func (b *pluginSchedulerBackend) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	// The serving plugin id is host-side evidence, not scheduler wire data: an
	// external provider records the verdict, not which local plugin served it.
	// Clearing it keeps the scheduler digest and encoding profile unchanged.
	record, err := daemonproto.GateAuditFor(b.router.Binding("daemon").Capabilities).Project(record)
	if err != nil {
		return err
	}
	record.Provider = ""
	return newPluginLifecycleBackend(b.router).schedulerCommand(ctx, record.TaskID, daemonproto.SchedulerLifecycleCommand{Kind: "gate_evaluation", Record: &record}, nil)
}

func (b *pluginSchedulerBackend) acquisition(ctx context.Context, token string) (daemonproto.SchedulerAcquisition, error) {
	if err := b.router.ValidateBindings("scheduler acquisition"); err != nil {
		return daemonproto.SchedulerAcquisition{}, err
	}
	if w, ok := queuecontract.AcquisitionFromContext(ctx); ok {
		if w.LeaseToken != token {
			return daemonproto.SchedulerAcquisition{}, daemonproto.ErrorWithKind("CONFLICT", "scheduler token does not match capture", daemonproto.ErrorKindLifecycleFenced)
		}
		return hostproto.SchedulerAcquisitionFromLease(w), nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ok := b.acquisitions[token]
	if !ok {
		return a, daemonproto.ErrorWithKind("CONFLICT", "scheduler capture unavailable", daemonproto.ErrorKindLifecycleRequired)
	}
	return a, nil
}
func (b *pluginSchedulerBackend) NotifyAcquisitionLoss(ctx context.Context, w daemon.WorkLease) error {
	a := hostproto.SchedulerAcquisitionFromLease(w)
	return b.route(ctx, daemonproto.MethodSchedulerLeaseLost, daemonproto.SchedulerLeaseLostParams{Version: 1, Acquisition: a, Reason: string(executor.LeaseLossRenewalUnavailable)}, nil)
}

// --- daemon.ScopeProvider ---

func (b *pluginSchedulerBackend) Recompute(ctx context.Context) error {
	var out daemonproto.SchedulerScopeResult
	if err := b.route(ctx, daemonproto.MethodSchedulerScopeRecompute, struct{}{}, &out); err != nil {
		return err
	}
	b.setFrontier(out.FrontierIDs)
	return nil
}

func (b *pluginSchedulerBackend) CurrentScope() []string {
	if err := b.router.ValidateBindings("scheduler scope"); err != nil {
		slog.Warn("scheduler scope unavailable", "error", err)
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.cachedFrontier...)
}

func (b *pluginSchedulerBackend) OnItemComplete(ctx context.Context, itemKey, scopeID string) (bool, error) {
	var out daemonproto.SchedulerOnItemCompleteResult
	if err := b.route(ctx, daemonproto.MethodSchedulerScopeOnItemComplete,
		daemonproto.SchedulerOnItemCompleteParams{ItemKey: itemKey, ScopeID: scopeID}, &out); err != nil {
		return false, err
	}
	b.setFrontier(out.FrontierIDs)
	return out.ScopeChanged, nil
}

func (b *pluginSchedulerBackend) setFrontier(ids []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cachedFrontier = append([]string(nil), ids...)
}

func (b *pluginSchedulerBackend) route(ctx context.Context, method string, params any, out any) error {
	return routeDaemonMethod(ctx, b.router, "scheduler", method, params, out, mapPluginSchedulerError)
}

// mapPluginSchedulerError maps the shared wire protocol codes back to the
// neutral daemon.Queue sentinel errors so callers can errors.Is against them
// exactly as they do with the in-process SDLCQueueProvider. Which sentinel a
// code maps to is host client policy, not wire contract — only the code
// vocabulary lives in daemonproto.
func mapPluginSchedulerError(err error) error {
	var pe *plugin.ProtocolError
	if errors.As(err, &pe) {
		switch pe.Code {
		case hostproto.CodeNoWork:
			return daemon.ErrNoWork
		case hostproto.CodeLeaseConflict:
			return daemon.ErrLeaseConflict
		case daemonproto.CodeLeaseNotFound:
			return daemon.ErrLeaseUnknown
		}
	}
	return err
}

var (
	_ daemon.Queue                    = (*pluginSchedulerBackend)(nil)
	_ daemon.ScopeProvider            = (*pluginSchedulerBackend)(nil)
	_ executor.GateEvaluationRecorder = (*pluginSchedulerBackend)(nil)
)

func (b *pluginSchedulerBackend) forget(a daemonproto.SchedulerAcquisition) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.acquisitions[a.Lease.Token] == a {
		delete(b.acquisitions, a.Lease.Token)
	}
}
