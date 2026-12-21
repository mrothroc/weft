package app

import (
	"context"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/plugin"
)

// Reconcile checks storage independently. The daemon latch does not pin storage.
func (a *App) Reconcile(ctx context.Context, req reconcile.Request, source reconciliation.Source) (*reconcile.Report, error) {
	router := a.DaemonComponentRouter()
	refused := func(err error) error {
		diagnostic := "select one active daemon and storage owner"
		if plugin.IsDaemonRestartRequired(err) {
			diagnostic = err.Error()
		}
		return &reconcile.Refusal{Reason: "owner_unavailable", Diagnostic: diagnostic, Cause: err}
	}
	if router == nil || !router.IsPinned() {
		return nil, refused(nil)
	}
	d := router.Binding("daemon")
	store := router.Manager().ComponentBindings("storage")[0]
	check := func() error {
		if err := router.ValidateBindings("reconcile"); err != nil {
			return refused(err)
		}
		if d.Owner == "" || d.Owner != store.Owner || store.Validate() != nil || d.Validate() != nil || !store.Same(router.Manager().ComponentBindings("storage")[0]) {
			return refused(nil)
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	var base, runtime bool
	for _, c := range d.Capabilities {
		switch c.Name {
		case daemonproto.CapabilityReconcile:
			base = true
		case daemonproto.CapabilityReconcileRuntime:
			runtime = true
		}
	}
	if !base {
		return nil, &reconcile.Refusal{Reason: "observation_unsupported", Diagnostic: "upgrade the selected provider for read-only reconciliation"}
	}
	inquiry := reconciliation.Inquiry{Owner: d.Owner, RuntimeSupported: runtime, Source: source, Resolver: a.reconcileResolver}
	inquiry.Route = func(ctx context.Context, p *transport.Request) (*transport.Response, error) {
		if err := check(); err != nil {
			return nil, err
		}
		response, err := router.RouteDaemon(plugin.WithPrivateDiagnostics(ctx), p)
		if plugin.IsDaemonRestartRequired(err) {
			return nil, refused(err)
		}
		if e := check(); e != nil {
			return nil, e
		}
		return response, err
	}
	report, err := inquiry.Run(ctx, req)
	if e := check(); e != nil {
		return nil, e
	}
	return report, err
}
