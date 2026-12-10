package mcp

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/internal/plugin"
)

// DefaultWorkerLaneTTL is the default refresh interval for WorkerLaneSnapshotter.
// Worker availability is dynamic (workers come and go), so the snapshot is
// refreshed at most once per TTL to avoid hammering the underlying WorkerLister
// on every MCP tool call.
const DefaultWorkerLaneTTL = 5 * time.Second

// WorkerLaneSnapshot captures the currently visible execution lanes derived
// from WorkerLister output. It is domain-neutral capacity information (local
// engines, remote workers online, cloud dispatch availability) and names no
// SDLC concept — the host produces it; SDLC-aware rendering happens plugin-side.
type WorkerLaneSnapshot struct {
	BindingError  string   `json:"binding_error,omitempty"`
	LocalEngines  []string `json:"local_engines,omitempty"`
	RemoteOnline  int      `json:"remote_online,omitempty"`
	CloudDispatch bool     `json:"cloud_dispatch,omitempty"`
}

// Empty reports whether no execution lanes are currently visible.
func (s WorkerLaneSnapshot) Empty() bool {
	return len(s.LocalEngines) == 0 && s.RemoteOnline == 0 && !s.CloudDispatch
}

// Summary renders a human-readable description of the visible execution lanes.
// Returns "" when no lanes are visible.
func (s WorkerLaneSnapshot) Summary() string {
	if s.Empty() {
		return ""
	}

	parts := make([]string, 0, 3)
	if len(s.LocalEngines) > 0 {
		parts = append(parts, fmt.Sprintf("Local engines: %s.", strings.Join(s.LocalEngines, ", ")))
	}
	if s.RemoteOnline > 0 {
		parts = append(parts, fmt.Sprintf("Remote workers: %d online.", s.RemoteOnline))
	}
	if s.CloudDispatch {
		parts = append(parts, "Push-based remote dispatch: available.")
	}
	return strings.Join(parts, " ")
}

// SnapshotFromWorkers derives a WorkerLaneSnapshot from a worker list. It groups
// by WorkerInfo.Source: "configured" contributes its (non-empty, deduplicated,
// sorted) engines — these are the executors the project's daemon.yaml declares
// and thus the engines a dispatch can actually reach; "local" rows are live
// worker PROCESSES and contribute no engines of their own (their engines were
// never a dispatch source here); "remote" increments the online count when the
// worker status is online-like; "cloud" sets CloudDispatch. An empty or nil list
// yields the zero value (Empty()==true). This is a pure function — the same
// input always yields the same output.
func SnapshotFromWorkers(workers []WorkerInfo) WorkerLaneSnapshot {
	if len(workers) == 0 {
		return WorkerLaneSnapshot{}
	}

	localEngineSet := map[string]struct{}{}
	remoteOnline := 0
	cloudAvailable := false
	for _, w := range workers {
		switch w.Source {
		case SourceConfigured:
			for _, e := range w.Engines {
				if e != "" {
					localEngineSet[e] = struct{}{}
				}
			}
		case SourceLocal:
			// Live worker processes are liveness, not dispatch capacity; they do
			// not contribute engines to the lane hint. The hint reflects the
			// project's configured executors (see configuredRows).
		case SourceRemote:
			if isWorkerOnline(w.Status) {
				remoteOnline++
			}
		case SourceCloud:
			cloudAvailable = true
		}
	}

	var engines []string
	if len(localEngineSet) > 0 {
		engines = make([]string, 0, len(localEngineSet))
		for e := range localEngineSet {
			engines = append(engines, e)
		}
		sort.Strings(engines)
	}

	return WorkerLaneSnapshot{
		LocalEngines:  engines,
		RemoteOnline:  remoteOnline,
		CloudDispatch: cloudAvailable,
	}
}

// WorkerLaneSnapshotter wraps a WorkerLister with a time-based cache so that
// hint-injection paths can derive a lane snapshot without hammering the
// underlying lister (which may make a network call) on every MCP tool call.
// The cache refreshes at most once per TTL.
type WorkerLaneSnapshotter struct {
	validateBindings func(string) error
	lister           WorkerLister
	ttl              time.Duration

	// mu guards the cached state and restart latch,
	// never the underlying lister I/O — ListWorkers runs OUTSIDE the lock so a
	// slow refresh can't head-of-line-block concurrent tool calls.
	mu         sync.Mutex
	workers    []WorkerInfo
	fetchedAt  time.Time
	fetched    bool
	refreshing bool
	bindingErr error // restart latch; never serve cached workers after it
}

// NewWorkerLaneSnapshotter creates a snapshotter that refreshes worker status at
// most once every ttl. If lister is nil the snapshotter is inert (Snapshot
// always returns the zero value). A non-positive ttl falls back to
// DefaultWorkerLaneTTL.
func NewWorkerLaneSnapshotter(lister WorkerLister, ttl time.Duration) *WorkerLaneSnapshotter {
	if ttl <= 0 {
		ttl = DefaultWorkerLaneTTL
	}
	return &WorkerLaneSnapshotter{
		lister: lister,
		ttl:    ttl,
	}
}

// Snapshot returns the currently visible execution lanes derived from worker
// status. When the lister is unavailable or there are no visible lanes, it
// returns the zero value.
func (c *WorkerLaneSnapshotter) Snapshot(ctx context.Context) WorkerLaneSnapshot {
	if c != nil && c.validateBindings != nil {
		if err := c.validateBindings("worker lanes"); err != nil {
			if plugin.IsDaemonRestartRequired(err) {
				c.mu.Lock()
				c.workers = nil
				c.fetched = false
				c.bindingErr = err
				c.mu.Unlock()
			}
			return WorkerLaneSnapshot{BindingError: err.Error()}
		}
	}
	if c == nil || c.lister == nil {
		return WorkerLaneSnapshot{}
	}
	workers, err := c.get(ctx)
	if err != nil {
		return WorkerLaneSnapshot{BindingError: err.Error()}
	}
	return SnapshotFromWorkers(workers)
}

// get returns the cached worker list, refreshing if stale. The underlying
// ListWorkers I/O runs WITHOUT the lock held: the lock is taken only to read the
// cache, to elect a single refresher, and to publish the result. Concurrent
// callers that arrive while a refresh is in flight (or that hit a fresh cache)
// return the current cached value immediately rather than blocking on the I/O.
// On refresh failure the last good list is retained (it may be nil before the
// first successful fetch), so a transient lister error doesn't blank the hint.
// A restart latch clears the list and permanently surfaces the binding error.
func (c *WorkerLaneSnapshotter) get(ctx context.Context) ([]WorkerInfo, error) {
	c.mu.Lock()
	if c.bindingErr != nil {
		err := c.bindingErr
		c.mu.Unlock()
		return nil, err
	}
	fresh := c.fetched && time.Since(c.fetchedAt) < c.ttl
	if fresh || c.refreshing {
		// Cache is fresh, or another goroutine is already refreshing — serve the
		// current value without blocking on I/O.
		workers := c.workers
		c.mu.Unlock()
		return workers, nil
	}
	// Elect this goroutine as the single refresher. Clear the flag via defer so a
	// panic in ListWorkers can't leave refreshing stuck (which would wedge the
	// cache into permanently serving stale data).
	c.refreshing = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.refreshing = false
		c.mu.Unlock()
	}()

	workers, err := c.lister.ListWorkers(ctx)

	c.mu.Lock()
	if c.bindingErr != nil {
		bindingErr := c.bindingErr
		c.mu.Unlock()
		return nil, bindingErr
	}
	if plugin.IsDaemonRestartRequired(err) {
		c.workers = nil
		c.fetched = false
		c.bindingErr = err
		c.mu.Unlock()
		return nil, err
	}
	if err != nil {
		slog.Warn("worker lane snapshot refresh failed", "error", err)
		workers = c.workers // retain last good
	} else {
		c.workers = workers
		c.fetchedAt = time.Now()
		c.fetched = true
	}
	c.mu.Unlock()
	return workers, nil
}

// isWorkerOnline reports whether a remote worker status string represents an
// online/available worker.
func isWorkerOnline(status string) bool {
	switch status {
	case "online", "idle", "active", "available":
		return true
	default:
		return false
	}
}
