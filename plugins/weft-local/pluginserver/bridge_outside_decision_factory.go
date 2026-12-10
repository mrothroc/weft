package pluginserver

import (
	"context"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// RegisterInactiveNativeDecisionProfile constructs the complete native profile
// only for explicit composition. Normal startup never calls this entry point.
func RegisterInactiveNativeDecisionProfile(r *Registry, p *local.Plugin, b *service.DecisionPublicationBackend) error {
	_, err := registerInactiveNativeDecisionProfile(r, p, b)
	return err
}

func registerInactiveNativeDecisionProfile(r *Registry, p *local.Plugin, b *service.DecisionPublicationBackend) (*nativeWorkerDecisionBackend, error) {
	if r == nil || p == nil || !completeNativeDecisionBackend(b) || p.Store() != b.Store {
		return nil, lifecycleBridgeUnavailable()
	}
	// A complete profile owns registration once. Replacing an already wired
	// runtime would strand its immutable captures and create a second owner.
	if r.hasMethods(host.ComponentDaemon, []string{host.MethodWorkerRegister}) {
		return nil, lifecycleBridgeUnavailable()
	}
	RegisterPluginHandlers(r, p)
	var registration DaemonWorkerRegistration
	RegisterDaemonWorkerHandlers(r, p, func(value DaemonWorkerRegistration) {
		registration = value
		// This same lazy owner checks the native owner, rather than opening or
		// delivering the retired legacy outbox. Ordinary registration retains
		// the default legacy startup check.
		value.backend.build = func() (*daemonWorkerBackend, error) {
			return newDaemonWorkerBackend(p, func() error {
				_, err := b.Store.DispatchAcceptanceContract(context.Background())
				return err
			})
		}
	})
	bound := &nativeWorkerDecisionBackend{DecisionPublicationBackend: b, registration: registration}
	r.registerInactiveDecisionHandlers(func() (public.OutsideDecisionBackend, error) {
		if !completeNativeDecisionBackend(b) || p.Store() != b.Store {
			return nil, lifecycleBridgeUnavailable()
		}
		return bound, nil
	}, func() (public.DispatchSettlementBackend, error) {
		if !completeNativeDecisionBackend(b) || p.Store() != b.Store {
			return nil, lifecycleBridgeUnavailable()
		}
		return b.Store.SettlementBackend(), nil
	})
	return bound, nil
}
func completeNativeDecisionBackend(b *service.DecisionPublicationBackend) bool {
	if b == nil || b.Store == nil || b.Worker == nil || b.Adhoc == nil || b.Tasks == nil || b.History == nil {
		return false
	}
	c := b.Adhoc
	return c.Store == b.Store && c.TaskService != nil && c.Root == b.Store.WorkflowProjectRoot() && c.Bootstrap.Version == 1 && len(c.Bootstrap.Keys) > 0 && c.Bootstrap.Audience == c.Attachment.Audience && c.Attachment.SourceRoot == c.Root && c.Attachment.StoreID == c.StoreID
}

// DaemonWorkerRegistration is an opaque registrar capture. Explicit profiles
// reuse this registration's lazy runtime; they cannot replace its binding.
type DaemonWorkerRegistration struct{ backend *lazyDaemonWorkerBackend }

type nativeWorkerDecisionBackend struct {
	*service.DecisionPublicationBackend
	registration DaemonWorkerRegistration
}

func (b *nativeWorkerDecisionBackend) withWorker(ctx context.Context, a *public.OutsideDecisionWorkerAuthority, effect func(context.Context, *service.DecisionPublicationBackend) error) error {
	if a == nil || b.registration.backend == nil {
		return public.LifecycleInvalid("outside_decision_authority")
	}
	runtime, err := b.registration.backend.resolve()
	if err != nil {
		return err
	}
	ctx, done := runtime.beginWorkerRequest(ctx)
	defer done()
	fixed := runtime.requestBinding(ctx)
	if fixed == nil || fixed.leaser == nil || fixed.acquisitionRoot != b.Store.WorkflowProjectRoot() {
		return lifecycleBridgeUnavailable()
	}
	runtime.mu.Lock()
	capture, known := runtime.executions[a.ExecutionID]
	runtime.mu.Unlock()
	if !known {
		return executor.ErrInvalidRunBinding
	}
	release, err := acquireExecutionMutation(ctx, runtime, capture.binding)
	if err != nil {
		return err
	}
	defer release()
	ctx, err = runtime.executionContext(ctx, public.WorkerExecutionBinding{ExecutionID: a.ExecutionID, Lease: &a.Lease, Run: &a.Run, RunContractVersion: host.WorkerBindingContractVersion(a.Run)}, a.Source.EntityRef)
	if err != nil {
		return err
	}
	// The registered leaser owns the native writer check. Its clock and root
	// must be the same as those that issued the captured grant.
	backend := *b.DecisionPublicationBackend
	backend.Worker = fixed.leaser
	return effect(ctx, &backend)
}

func (b *nativeWorkerDecisionBackend) SelectionAuthorize(ctx context.Context, p public.OutsideDecisionSelectionAuthorizeParams) (out public.OutsideDecisionSelectionAuthorizeResult, err error) {
	err = b.withWorker(ctx, p.Authority.Worker, func(ctx context.Context, backend *service.DecisionPublicationBackend) error {
		var e error
		out, e = backend.SelectionAuthorize(ctx, p)
		return e
	})
	return out, err
}
func (b *nativeWorkerDecisionBackend) Publish(ctx context.Context, p public.OutsideDecisionPublishParams) (out public.OutsideDecisionPublishResult, err error) {
	if p.Authority.Kind != "worker" {
		return b.DecisionPublicationBackend.Publish(ctx, p)
	}
	err = b.withWorker(ctx, p.Authority.Worker, func(ctx context.Context, backend *service.DecisionPublicationBackend) error {
		var e error
		out, e = backend.Publish(ctx, p)
		if e == nil {
			runtime, resolveErr := b.registration.backend.resolve()
			if resolveErr != nil {
				return resolveErr
			}
			runtime.settleExecution(ctx)
		}
		return e
	})
	return out, err
}
