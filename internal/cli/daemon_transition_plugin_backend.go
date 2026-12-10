package cli

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

// The gated-dispatch protocol wire contract (scheduler_evaluate_transition +
// the param/result structs) is the shared declaration in
// internal/daemon/daemonproto — imported by this driver AND the plugin
// handler (plugins/weft-local/pluginserver/bridge_daemon_dispatch.go) so the
// two sides cannot drift.

// pluginTransitionBackend is the host-side NEUTRAL driver for store-backed
// transition preconditions. It implements process.PreconditionRouter by routing
// scheduler_evaluate_transition requests to the plugin subprocess over the
// "daemon" stdio component. Its method signatures reference only neutral types
// (process.*, coreresult.*) — no plugins/weft-local import — so T2 can install
// it on the daemon-mode process.Orchestrator and run that Orchestrator with an
// EMPTY in-process PreconditionRegistry, dropping the in-process plugin
// precondition initialization from daemon_runtime.go.
//
// It mirrors the scheduler-mode pluginSchedulerBackend (daemon_scheduler_plugin_backend.go).
type pluginTransitionBackend struct {
	router *plugin.ComponentRouter
}

// newPluginTransitionBackend constructs the precondition router driver. The
// returned value satisfies process.PreconditionRouter; the daemon orchestrator
// receives it through process.OrchestratorDeps.PreconditionRouter.
func newPluginTransitionBackend(router *plugin.ComponentRouter) *pluginTransitionBackend {
	return &pluginTransitionBackend{router: router}
}

// EvaluatePreconditions routes the transition's matching precondition checks to
// the plugin, which evaluates them against its own canonical store and returns
// an allow/deny decision. The host sends only the neutral subject (id/status) —
// the plugin reloads the authoritative task row. A returned error is a
// transport/evaluator failure (e.g. UNKNOWN_PRECONDITION, store error); a
// business denial is PreconditionDecision{Allow:false}.
func (b *pluginTransitionBackend) EvaluatePreconditions(ctx context.Context, req *process.PreconditionRouteRequest) (*process.PreconditionDecision, error) {
	if req == nil {
		return nil, fmt.Errorf("nil precondition route request")
	}

	params := daemonproto.EvaluateTransitionParams{
		ProcessName: req.ProcessName,
		From:        req.From,
		To:          req.To,
		Checks:      req.Checks,
		Subject: daemonproto.TransitionSubject{
			ID:     req.Subject.ID,
			Status: req.Subject.Status,
		},
	}

	var out daemonproto.EvaluateTransitionResult
	if err := b.route(ctx, daemonproto.MethodSchedulerEvaluateTransition, params, &out); err != nil {
		return nil, err
	}

	return &process.PreconditionDecision{
		Allow:      out.Allow,
		Reason:     out.Reason,
		Violations: out.Violations,
	}, nil
}

func (b *pluginTransitionBackend) route(ctx context.Context, method string, params any, out any) error {
	return routeDaemonMethod(ctx, b.router, "transition", method, params, out, mapPluginTransitionError)
}

// mapPluginTransitionError surfaces the wire protocol codes as descriptive
// errors. Unlike the scheduler queue sentinels (NO_WORK/LEASE_*), the
// precondition surface has no neutral sentinel set the host matches on — a
// denial is carried in the result body (Allow=false), and a protocol error
// here is a genuine evaluator/transport fault (UNKNOWN_PRECONDITION, NOT_FOUND,
// INVALID_PARAMS, INTERNAL) that must abort the transition with an error rather
// than silently denying it.
func mapPluginTransitionError(err error) error {
	var pe *plugin.ProtocolError
	if errors.As(err, &pe) {
		return plugin.WithProtocolErrorText(pe, fmt.Sprintf("precondition evaluation failed [%s]: %s", pe.Code, pe.Message))
	}
	return err
}

var _ process.PreconditionRouter = (*pluginTransitionBackend)(nil)
