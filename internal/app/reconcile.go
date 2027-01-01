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
func (a *App) Reconcile(ctx context.Context, req reconcile.Request, source reconciliation.Source, submit reconciliation.Submit) (*reconciliation.Result, error) {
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
	var base, runtime, actions bool
	for _, c := range d.Capabilities {
		switch c.Name {
		case daemonproto.CapabilityReconcileActions:
			actions = c.Trust == "local" || c.Trust == "cloud"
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
	report, err := inquiry.Observe(ctx, req)
	if e := check(); e != nil {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	if submit == nil {
		return &reconciliation.Result{Report: report}, nil
	}
	// Validate the owner, but worker routing does not select placement.
	// Reconciliation always dispatches ad hoc on the calling host.
	if _, err := ResolveDaemonOwner(router, source.Root); err != nil {
		return nil, refused(err)
	}
	if !actions || !runtime {
		return nil, &reconcile.Refusal{Reason: "actions_unsupported", Diagnostic: "--apply requires one daemon and storage owner with " +
			daemonproto.CapabilityReconcileRuntime + " and " + daemonproto.CapabilityReconcileActions +
			". Select a local owner such as weft-local or an authenticated cloud-trusted owner with both capabilities, or omit --apply for a report."}
	}
	res, err := inquiry.Apply(ctx, report, submit)
	if e := check(); e != nil {
		return nil, e
	}
	return res, err
}
