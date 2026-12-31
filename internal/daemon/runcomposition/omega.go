package runcomposition

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// pluginOmegaQuerier implements core/worker.OmegaQuerier by routing to the
// plugin's daemon.metrics handler. An answer is a WEAK_ENGINE signal only when
// the provider declares daemonproto.CapabilityScopedOmega and echoes the
// requested project, model, effort and gate.
type pluginOmegaQuerier struct {
	router DaemonRouter
	scoped bool

	mu      sync.Mutex
	latched bool // restart required; never reuse or repopulate old metrics
}

func omegaProvider(router *plugin.ComponentRouter) worker.OmegaQuerier {
	if router == nil || !router.HasDaemonProvider() {
		return nil
	}
	q := &pluginOmegaQuerier{router: router}
	for _, capability := range router.Binding("daemon").Capabilities {
		if capability.Name == daemonproto.CapabilityScopedOmega {
			q.scoped = true
		}
	}
	return q
}

func (q *pluginOmegaQuerier) GetEngineOmegaAtGate(ctx context.Context, engine, gateName string) (float64, bool) {
	return q.GetOmega(ctx, worker.OmegaQuery{Engine: engine, GateName: gateName})
}

func (q *pluginOmegaQuerier) unavailable(err error) (float64, bool) {
	if plugin.IsDaemonRestartRequired(err) {
		q.mu.Lock()
		q.latched = true
		q.mu.Unlock()
		slog.Warn("worker omega requires daemon restart", "error", err)
	} else {
		slog.Warn("worker omega unavailable")
	}
	return 0, false
}

func (q *pluginOmegaQuerier) GetOmega(ctx context.Context, query worker.OmegaQuery) (float64, bool) {
	if guard, ok := q.router.(interface{ ValidateBindings(string) error }); ok {
		if err := guard.ValidateBindings("worker omega"); err != nil {
			return q.unavailable(err)
		}
	}
	if query.Engine == "" || ctx.Err() != nil || !q.scoped {
		return 0, false
	}
	return q.scopedOmega(ctx, query)
}

func (q *pluginOmegaQuerier) isLatched() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.latched
}

// Resolve the project through the pinned provider. A missing scope or a
// sparse score must never trigger an unfiltered read or a legacy cache hit.
func (q *pluginOmegaQuerier) scopedOmega(ctx context.Context, in worker.OmegaQuery) (float64, bool) {
	if in.TaskID == "" || q.isLatched() {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var view daemon.TaskGetResult
	if err := routeWithContext(ctx, q.router, daemon.MethodTaskGet, daemon.TaskGetParams{TaskID: in.TaskID}, &view); err != nil {
		return q.unavailable(err)
	}
	if ctx.Err() != nil || q.isLatched() || !view.Found || view.Task == nil || view.Task.ID != in.TaskID || strings.TrimSpace(view.Task.ContainerID) == "" {
		return 0, false
	}
	params := daemonproto.MetricsParams{Engine: in.Engine, Effort: in.Effort, ProjectID: view.Task.ContainerID}
	if strings.TrimSpace(in.Model) != "" {
		params.Model, params.GateName = in.Model, in.GateName
	}
	var scores map[string]daemonproto.OmegaScore
	if err := routeWithContext(ctx, q.router, daemonproto.MethodMetrics, params, &scores); err != nil {
		return q.unavailable(err)
	}
	s, ok := scores[in.Engine]
	if !ok || q.isLatched() || ctx.Err() != nil {
		return 0, false
	}
	if s.Effort != params.Effort || s.ProjectID != params.ProjectID || s.Model != params.Model || s.GateName != params.GateName {
		return 0, false
	}
	if s.Omega < 0 || s.Omega > 1 || s.Stable && (s.SampleSize < 2 || s.Pairs < 1) {
		return 0, false
	}
	return s.Omega, s.Stable
}
