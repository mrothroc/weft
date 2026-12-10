package cli

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// This file is the host-side, DOMAIN-NEUTRAL omega data source. It implements
// core/worker.OmegaQuerier by routing engine-omega lookups to the active plugin
// over the daemon.* stdio protocol (daemon.metrics). It imports only
// core/worker, neutral internal routing packages and the stdlib — NO
// plugins/weft-local. This is what lets the daemon worker's WEAK_ENGINE
// escalation path consult real engine omega without core knowing where the
// metrics come from (the remote daemon provider in cloud mode, nothing in
// pure-local mode).
//
// Omega is a per-engine statistic (mean pairwise Jaccard similarity of gate
// violation categories): a high omega means an engine fails the same way at
// every gate, i.e. it is too weak for the work. The gate name is part of the
// OmegaQuerier contract but the underlying metric is keyed by engine, so the
// gate argument is informational only.
//
// To avoid a per-gate HTTP round-trip (the plugin's metrics handler fetches the
// full omega map from the remote daemon provider), the backend caches the whole map for a short TTL and
// serves every engine lookup within that window from memory.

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
// plugin's daemon.metrics handler and caching the result with a TTL.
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
	ttl    time.Duration

	mu         sync.Mutex
	cache      map[string]omegaEntry
	fetched    time.Time
	hasCache   bool
	latched    bool // restart required; never reuse or repopulate old metrics
	refreshing bool // true while one goroutine holds the in-flight refresh
}

// NewPluginOmegaQuerier builds a protocol-backed, TTL-cached omega querier over
// the given daemon router.
func NewPluginOmegaQuerier(router DaemonRouter) worker.OmegaQuerier {
	return &pluginOmegaQuerier{router: router, ttl: defaultOmegaCacheTTL}
}

var _ worker.OmegaQuerier = (*pluginOmegaQuerier)(nil)

// GetEngineOmegaAtGate returns the omega score and stability flag for the given
// engine. When there are no usable metrics, including after a restart latch,
// it returns (0, false) so the WEAK_ENGINE escalation path treats the engine as
// not-too-weak rather than escalating on missing data. The gate name is part of
// the contract but does not select the metric (omega is per-engine); it is
// accepted for API compatibility and future per-gate metrics.
func (q *pluginOmegaQuerier) GetEngineOmegaAtGate(ctx context.Context, engine, gateName string) (omega float64, stable bool) {
	if guard, ok := q.router.(interface{ ValidateBindings(string) error }); ok {
		if err := guard.ValidateBindings("worker omega"); err != nil {
			if plugin.IsDaemonRestartRequired(err) {
				q.mu.Lock()
				q.cache = nil
				q.hasCache = false
				q.latched = true
				q.mu.Unlock()
			}
			slog.Warn("worker omega unavailable", "error", err)
			return 0, false
		}
	}
	m := q.omegaMap(ctx)
	if m == nil {
		return 0, false
	}
	if entry, ok := lookupEngineOmega(m, engine); ok {
		return entry.Omega, entry.Stable
	}
	return 0, false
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
	if err := routeDaemonBackend(q.router, "omega", daemonproto.MethodMetrics, daemonproto.MetricsParams{}, &out); err != nil {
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
