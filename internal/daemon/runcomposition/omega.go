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

// defaultOmegaCacheTTL is the cache lifetime for the omega map. Omega shifts
// slowly (it aggregates many gate evaluations), so a few minutes of staleness
// is acceptable and removes the per-gate HTTP cost.
const defaultOmegaCacheTTL = 5 * time.Minute

// omegaEntry is the neutral subset of the plugin's per-engine omega payload the
// host needs for an escalation decision. The plugin returns the full remote-provider
// omega JSON (omega, stable, sample_size, pairs, gates …); the host decodes only
// these two fields.
type omegaEntry struct {
	Omega  float64 `json:"omega"`
	Stable bool    `json:"stable"`
}

// pluginOmegaQuerier implements core/worker.OmegaQuerier by routing to the
// plugin's daemon.metrics handler. Only legacy maps are cached.
//
// Concurrency contract: the daemon-protocol refresh (q.fetch) is a synchronous
// stdio RPC that can stall if the plugin hangs. The mutex is therefore NEVER
// held across that RPC. A single in-flight refresh is coalesced via the
// refreshing flag (a stdlib singleflight); concurrent readers that arrive
// during a refresh are not blocked — they are served the last-good cache (or
// nil when none exists yet) and return immediately rather than queueing behind
// the refresh I/O.
type pluginOmegaQuerier struct {
	router DaemonRouter
	scoped bool
	ttl    time.Duration

	mu         sync.Mutex
	cache      map[string]omegaEntry
	fetched    time.Time
	hasCache   bool
	latched    bool // restart required; never reuse or repopulate old metrics
	refreshing bool // true while one goroutine holds the in-flight refresh
}

func omegaProvider(router *plugin.ComponentRouter) worker.OmegaQuerier {
	if router == nil || !router.HasDaemonProvider() {
		return nil
	}
	q := &pluginOmegaQuerier{router: router, ttl: defaultOmegaCacheTTL}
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
		q.cache = nil
		q.hasCache = false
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
	if query.Engine == "" || ctx.Err() != nil {
		return 0, false
	}
	if q.scoped {
		return q.scopedOmega(ctx, query)
	}
	entry, _ := lookupEngineOmega(q.omegaMap(ctx), query.Engine)
	if ctx.Err() != nil || q.isLatched() {
		return 0, false
	}
	return entry.Omega, entry.Stable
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
	params := daemonproto.MetricsParams{Engine: in.Engine, ProjectID: view.Task.ContainerID}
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
	if s.ProjectID != params.ProjectID || s.Model != params.Model || s.GateName != params.GateName {
		return 0, false
	}
	if s.Omega < 0 || s.Omega > 1 || s.Stable && (s.SampleSize < 2 || s.Pairs < 1) {
		return 0, false
	}
	return s.Omega, s.Stable
}

// omegaMap returns the cached omega map, refreshing it over the daemon protocol
// when the cache is empty or expired. A fetch failure leaves any prior cache in
// place (so a transient plugin error does not flap escalation decisions) and
// returns the last good map, or nil when no map has ever been fetched.
// A restart latch clears the map and prevents subsequent cache reads or refreshes.
//
// The mutex is held only to inspect and update cache state, never across the
// fetch RPC: the refreshing goroutine releases the lock before calling q.fetch
// and re-acquires it to publish the result. Concurrent readers that find the
// cache stale while a refresh is already in flight do not block on the RPC —
// they immediately return the last-good cache (or nil), so one hung fetch can
// never stall every other worker goroutine.
func (q *pluginOmegaQuerier) omegaMap(ctx context.Context) map[string]omegaEntry {
	q.mu.Lock()
	if q.latched {
		q.mu.Unlock()
		return nil
	}

	fresh := q.hasCache && time.Since(q.fetched) < q.ttl
	// Refresh only when the cache needs it AND no other goroutine already owns
	// the in-flight refresh (singleflight coalescing).
	if fresh || q.refreshing {
		cache := q.cache
		q.mu.Unlock()
		return cache
	}

	// This goroutine owns the refresh. Release the lock so concurrent readers
	// are served from the existing cache while the RPC is in flight.
	q.refreshing = true
	q.mu.Unlock()

	freshMap, err := q.fetch(ctx)

	q.mu.Lock()
	q.refreshing = false
	if q.latched {
		q.mu.Unlock()
		return nil
	}
	if plugin.IsDaemonRestartRequired(err) {
		q.cache = nil
		q.hasCache = false
		q.latched = true
		q.mu.Unlock()
		slog.Warn("worker omega requires daemon restart", "error", err)
		return nil
	}
	if err != nil {
		// Degrade to the last good cache if we have one; otherwise nil.
		cache := q.cache
		q.mu.Unlock()
		return cache
	}

	q.cache = freshMap
	q.fetched = time.Now()
	q.hasCache = true
	cache := q.cache
	q.mu.Unlock()
	return cache
}

// fetch issues a single daemon.metrics round-trip and decodes the per-engine
// omega map. The plugin returns the raw remote-provider omega JSON (an object keyed by
// engine, or engine:model, name); the host decodes each value's omega/stable.
// A null/empty result decodes to an empty (non-nil) map so a "no metrics yet"
// response is cached as a successful fetch rather than retried every gate.
func (q *pluginOmegaQuerier) fetch(ctx context.Context) (map[string]omegaEntry, error) {
	out := map[string]omegaEntry{}
	if err := routeWithContext(ctx, q.router, daemonproto.MethodMetrics, daemonproto.MetricsParams{}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// lookupEngineOmega resolves an engine to its omega entry. It first tries an
// exact key match, then falls back to any engine:model key whose engine prefix
// matches (omega may be computed at engine:model granularity). When multiple
// engine:model entries match, the highest omega wins — the weakest observed
// model for the engine, which is the conservative input for a WEAK_ENGINE
// escalation decision.
func lookupEngineOmega(m map[string]omegaEntry, engine string) (omegaEntry, bool) {
	if engine == "" {
		return omegaEntry{}, false
	}
	if entry, ok := m[engine]; ok {
		return entry, true
	}
	prefix := engine + ":"
	var best omegaEntry
	found := false
	for key, entry := range m {
		if strings.HasPrefix(key, prefix) {
			if !found || entry.Omega > best.Omega {
				best = entry
				found = true
			}
		}
	}
	return best, found
}
