package plugin

import (
	"context"
	"fmt"
	"time"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
)

type gateLimit struct {
	duration       time.Duration
	validatePolicy bool
}

func (g BundleGate) evaluationLimit() (gateLimit, error) {
	if g.EvaluationTimeout == "" && !g.ValidateEvaluationPolicy {
		return gateLimit{}, nil
	}
	d, err := time.ParseDuration(g.EvaluationTimeout)
	if err != nil || d <= 0 || d > transport.MaxGateEvaluation || g.Name == "" {
		return gateLimit{}, fmt.Errorf("gate %q evaluation_timeout %q requires a named gate and a positive duration up to %s", g.Name, g.EvaluationTimeout, transport.MaxGateEvaluation)
	}
	return gateLimit{d, g.ValidateEvaluationPolicy}, nil
}

// Snapshot only opt-ins, so an unrelated inventory edit does not change a pin.
func gateLimits(m *Manifest) map[string]gateLimit {
	if m == nil || m.Bundle == nil {
		return nil
	}
	var limits map[string]gateLimit
	for _, g := range m.Bundle.Gates {
		if g.EvaluationTimeout != "" {
			if limits == nil {
				limits = make(map[string]gateLimit)
			}
			limits[g.Name], _ = g.evaluationLimit() // checked by validateBundle
		}
	}
	return limits
}

type gateBudgetKey struct{}
type gateBudget struct {
	requestID string
	limit     time.Duration
}

func withGateBudget(ctx context.Context, req *Request, invocation *gateInvocation, limits map[string]gateLimit) context.Context {
	if invocation == nil || req.Component != "gates" || req.Method != "evaluate" {
		return ctx
	}
	if limit := limits[invocation.name].duration; limit > 0 {
		return context.WithValue(ctx, gateBudgetKey{}, gateBudget{req.RequestID, transport.GateRequestLimit(limit)})
	}
	return ctx
}

func requestLimit(ctx context.Context, req *Request, legacy time.Duration) (time.Duration, bool) {
	b, ok := ctx.Value(gateBudgetKey{}).(gateBudget)
	if ok && req.RequestID == b.requestID && req.Component == "gates" && req.Method == "evaluate" {
		return max(b.limit, legacy), true
	}
	return legacy, false
}

func declaredDeadline(limit time.Duration) error {
	return fmt.Errorf("%w: %w", gate.ErrEvaluationBudgetExhausted, &ProtocolError{Code: transport.ProtocolCodeTimeout, Message: fmt.Sprintf("request timed out after %s", limit)})
}
