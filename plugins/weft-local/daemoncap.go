package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// DaemonCapabilities is the plugin-owned behavior surface the pluginserver
// daemon bridges consume instead of reaching for a raw *sql.DB or the
// plugin's project root directly.
//
// It exists so the daemon bridges (worker, cost, lifecycle, gates) depend on
// behavior factories — "give me a task leaser", "give me a cost aggregator" —
// rather than on storage internals. A non-SQLite backend can satisfy this
// surface (or fail closed cleanly) without the bridges ever seeing a database
// handle. The previous public Plugin.SQLDB() and Plugin.ProjectRoot() methods
// leaked exactly those internals across the package boundary and were removed
// as part of the storage-containment work.
//
// The factories resolve the underlying *sql.DB lazily via the plugin's single
// sqliteDB() resolver, preserving the single-SQLite-opener invariant: the
// daemon leaser/aggregator share the SAME backing store the storage and
// enqueue handlers use, so there is never a second opener of the DB file (the
// schema-version-mismatch bug class).
type DaemonCapabilities struct {
	p *Plugin
}

// NewDispatchLifecycleBackend is an optional complete behavior factory. Absence
// refuses negotiation without opening another store or promising partial support.
func (c *DaemonCapabilities) NewDispatchLifecycleBackend() (daemonproto.DispatchLifecycleBackend, error) {
	if factory, ok := c.p.store.(interface {
		NewDispatchLifecycleBackend() (daemonproto.DispatchLifecycleBackend, error)
	}); ok {
		return factory.NewDispatchLifecycleBackend()
	}
	_, effects := c.p.store.(storage.DispatchLifecycleStore)
	_, reservations := c.p.store.(storage.DispatchSessionReservationStore)
	_, adoption := c.p.store.(storage.DispatchSessionExecutionValidator)
	_, admission := c.p.store.(storage.DispatchAdmissionStore)
	if effects && reservations && adoption && admission && c.p.services != nil && c.p.services.entity.Tasks != nil {
		return c.p.services.entity.Tasks.NewDispatchLifecycleBackend(c.p.store), nil
	}
	return nil, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "provider lifecycle storage unavailable", daemonproto.ErrorKindLifecycleRequired)
}

// DaemonCapabilities returns the plugin's daemon behavior capability surface.
// It is cheap (no store open); the underlying SQLite handle is resolved only
// when a factory method is called.
func (p *Plugin) DaemonCapabilities() *DaemonCapabilities {
	return &DaemonCapabilities{p: p}
}

// ProjectRoot returns the plugin's project root directory. It is a
// configuration value (used to locate the sibling daemon escalation store
// .weft/daemon.db and to root gate-registry config), NOT a storage handle —
// so exposing it on the capability surface does not leak storage internals.
func (c *DaemonCapabilities) ProjectRoot() string {
	return c.p.projectRoot
}

// PrepareWorkerStoreWrite opens the selected store for an admitted worker mutation.
func (c *DaemonCapabilities) PrepareWorkerStoreWrite(ctx context.Context) error {
	if _, lazy := c.p.store.(*lazyStore); !lazy {
		return nil
	}
	_, err := c.p.sqliteDBContext(storeinit.WithStoreMutation(ctx))
	return err
}

// NewTaskLeaser builds a SQLite-backed task leaser bound to the given worker
// identity and project root, reusing the plugin's already-open SQLite store.
//
// It fails closed when the plugin's store does not expose a SQLite handle
// (e.g. a non-SQLite WithStore test double): the resolver returns a clear
// incompatible/unavailable error, which the daemon bridge surfaces as a
// missing-capability protocol error rather than a nil-pointer panic. An empty
// projectRoot means "unscoped"; only registered engines are leasable.
func (c *DaemonCapabilities) NewTaskLeaser(workerID, projectRoot string, engines []string) (*sqlite.SQLiteTaskLeaser, error) {
	db, err := c.p.sqliteDB()
	if err != nil {
		return nil, err
	}
	return sqlite.NewSQLiteTaskLeaserWithProjectRoot(db, workerID, projectRoot, engines), nil
}

// NewCostAggregator builds a SQLite-backed cost aggregator over the plugin's
// already-open SQLite store. It fails closed (returning the resolver error)
// when the store does not expose a SQLite handle.
func (c *DaemonCapabilities) NewCostAggregator() (*sqlite.CostAggregator, error) {
	if _, lazy := c.p.store.(*lazyStore); !lazy {
		return newCostAggregator(c.p.sqliteDB)
	}
	return c.NewCostAggregatorContext(context.Background())
}

// NewCostAggregatorContext uses the same resolved SQLite store as NewCostAggregator.
func (c *DaemonCapabilities) NewCostAggregatorContext(ctx context.Context) (*sqlite.CostAggregator, error) {
	return newCostAggregator(func() (*sql.DB, error) { return c.p.sqliteDBReadContext(ctx) })
}

// StoreReadAbsent resolves the read view before a bridge constructs a backend.
func (c *DaemonCapabilities) StoreReadAbsent(ctx context.Context) (bool, error) {
	if lazy, ok := c.p.store.(*lazyStore); ok {
		view, err := lazy.resolveRead(ctx)
		return storeinit.IsEmptyReadStore(view), err
	}
	return false, nil
}

func newCostAggregator(open func() (*sql.DB, error)) (*sqlite.CostAggregator, error) {
	db, err := open()
	if err != nil {
		return nil, err
	}
	return sqlite.NewCostAggregator(db), nil
}

// RecordWorkerPulse writes the per-project liveness pulse a worker daemon emits
// at registration and on every heartbeat. It resolves the *sql.DB through the
// same single-opener resolver the leaser/aggregator factories use, so the pulse
// lands in the one store every other daemon handler reads and writes.
//
// Liveness is ADVISORY: the caller is expected to log a failure and continue,
// not to fail registration or a heartbeat. The consumer of this signal
// (redispatch) fails closed on a missing pulse, so a lost pulse degrades to a
// refusal on the dispatch side rather than an outage on the worker side.
func (c *DaemonCapabilities) RecordWorkerPulse(ctx context.Context, projectRoot, workerID string) error {
	db, err := c.p.sqliteDB()
	if err != nil {
		return err
	}
	return sqlite.RecordWorkerPulse(ctx, db, sqlite.WorkerLivenessRecord{
		ProjectRoot: projectRoot,
		WorkerID:    workerID,
	})
}

// DeleteWorkerPulse clears the pulse row for this worker on clean shutdown. It
// is keyed by (project root, worker id) so a stopping worker cannot erase a
// DIFFERENT worker's pulse for the same project.
//
// Like RecordWorkerPulse this is ADVISORY: the caller logs a failure and
// continues, because shutdown must not fail over bookkeeping. If the pulse
// survives, the host's staleness threshold still bounds how long the worker
// looks alive.
func (c *DaemonCapabilities) DeleteWorkerPulse(ctx context.Context, projectRoot, workerID string) error {
	db, err := c.p.sqliteDB()
	if err != nil {
		return err
	}
	return sqlite.DeleteWorkerPulse(ctx, db, projectRoot, workerID)
}

// ReadWorkerPulse returns the recorded pulse for a project root. A project with
// no recorded pulse returns sqlite.ErrWorkerLivenessNotFound — deliberately
// distinct from a store failure, because "no consumer is known" and "the store
// could not be read" are different answers to the dispatch-liveness question.
func (c *DaemonCapabilities) ReadWorkerPulse(ctx context.Context, projectRoot string) (sqlite.WorkerLivenessRecord, error) {
	db, err := c.p.sqliteDBReadContext(ctx)
	if errors.Is(err, storeinit.ErrCanonicalStoreAbsent) {
		return sqlite.WorkerLivenessRecord{}, sqlite.ErrWorkerLivenessNotFound
	}
	if err != nil {
		return sqlite.WorkerLivenessRecord{}, err
	}
	return sqlite.ReadWorkerPulse(ctx, db, projectRoot)
}

// ResolveGateRoot admits a docs-current workspace through the existing frozen
// review-root allowlist. Evidence carries a path, not an attested worker lease.
// The returned canonical path must be used directly as the evaluation root.
func (c *DaemonCapabilities) ResolveGateRoot(candidate string) (string, error) {
	if strings.TrimSpace(candidate) == "" || !filepath.IsAbs(candidate) {
		return "", fmt.Errorf("gate root must be a nonblank absolute directory")
	}
	resolved, allowed := c.p.reviewRootResolvedIfAllowed(candidate)
	if !allowed {
		return "", fmt.Errorf("gate root %q is outside the review-root allowlist (project root, review_roots, or a linked worktree of an allowed repository); ephemeral sandbox paths are not attested: configure a dedicated sandbox parent in review_roots before worker startup", candidate)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat gate root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("gate root %q must be a directory", candidate)
	}
	return resolved, nil
}
