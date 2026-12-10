package pluginruntime

import (
	"context"
	"fmt"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

// The gated-transition wire contract (scheduler_evaluate_transition + the
// param/result structs) is the shared declaration in
// internal/daemon/daemonproto — the same one the CLI daemon driver and the
// plugin handler compile against.

type protocolPreconditionRouter struct {
	router *plugin.ComponentRouter
}

// NewProtocolPreconditionRouter returns a process.PreconditionRouter backed by
// the active plugin's daemon scheduler_evaluate_transition method.
func NewProtocolPreconditionRouter(router *plugin.ComponentRouter) process.PreconditionRouter {
	if router == nil {
		return nil
	}
	return &protocolPreconditionRouter{router: router}
}

func (p *protocolPreconditionRouter) EvaluatePreconditions(ctx context.Context, req *process.PreconditionRouteRequest) (*process.PreconditionDecision, error) {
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
	if err := routeDaemon(ctx, p.router, daemonproto.MethodSchedulerEvaluateTransition, params, &out); err != nil {
		return nil, err
	}

	return &process.PreconditionDecision{
		Allow:      out.Allow,
		Reason:     out.Reason,
		Violations: out.Violations,
	}, nil
}

var _ process.PreconditionRouter = (*protocolPreconditionRouter)(nil)
