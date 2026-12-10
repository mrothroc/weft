package adhoclease

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
)

type enrollmentOwnerKey struct{}
type enrollmentOwnerAttemptObserverKey struct{}
type enrollmentOwnerScope struct {
	path     string
	context  context.Context
	lease    *enrollmentlock.Lease
	active   atomic.Bool
	borrowed bool
}

func enrollmentOwner(ctx context.Context, cfg Config) *enrollmentOwnerScope {
	owner, _ := ctx.Value(enrollmentOwnerKey{}).(*enrollmentOwnerScope)
	if owner == nil || !owner.active.Load() || owner.path != cfg.Path {
		return nil
	}
	return owner
}
func acquireEnrollmentOwner(ctx context.Context, cfg Config) (*enrollmentOwnerScope, error) {
	if owner := enrollmentOwner(ctx, cfg); owner != nil {
		if err := owner.lease.CheckOwner(); err != nil {
			return nil, err
		}
		return &enrollmentOwnerScope{path: cfg.Path, context: ctx, lease: owner.lease, borrowed: true}, nil
	}
	if ctx.Value(sourceWriterKey{}) != nil || ctx.Value(continuityScopeKey{}) != nil {
		return nil, enrollmentRecovery()
	}
	if observe, ok := ctx.Value(enrollmentOwnerAttemptObserverKey{}).(func()); ok {
		observe()
	}
	lease, err := enrollmentlock.Acquire(ctx, cfg.Path)
	if err != nil {
		return nil, err
	}
	owner := &enrollmentOwnerScope{path: cfg.Path, lease: lease}
	owner.active.Store(true)
	owner.context = context.WithValue(ctx, enrollmentOwnerKey{}, owner)
	return owner, nil
}
func (o *enrollmentOwnerScope) close() {
	if !o.borrowed {
		o.active.Store(false)
		o.lease.Close()
	}
}

// WithEnrollmentOwnership retains a source-bound proof outside initializer
// openers, writers and continuity. Nested enrollment borrows the active proof.
func WithEnrollmentOwnership(ctx context.Context, cfg Config, fn func(context.Context) error) error {
	owner, err := acquireEnrollmentOwner(ctx, cfg)
	if err != nil {
		return err
	}
	defer owner.close()
	return fn(owner.context)
}

// CheckEnrollmentOwnership is required before an initializer opens its handle.
func CheckEnrollmentOwnership(ctx context.Context, path string) error {
	owner := enrollmentOwner(ctx, Config{Path: path})
	if owner == nil {
		return enrollmentRecovery()
	}
	return owner.lease.BindJournal()
}

// SyncEnrollmentOwnership completes only positively selected startup controls.
func SyncEnrollmentOwnership(ctx context.Context, path string) error {
	owner := enrollmentOwner(ctx, Config{Path: path})
	if owner == nil {
		return enrollmentRecovery()
	}
	return owner.lease.Sync()
}

func startEnrollmentActivity(ctx context.Context, cfg Config) (context.Context, func() error, error) {
	return maintenance.StartHost(ctx, filepath.Dir(filepath.Dir(cfg.Path)), "enrollment", runtimepath.Inputs{RuntimeDir: cfg.Layout.Root})
}
