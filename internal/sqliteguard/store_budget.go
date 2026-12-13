package sqliteguard

import (
	"sync/atomic"
	"testing"
	"time"
)

// storeBudgetOverride is the test-only replacement for the fixed 5s bound on a
// fresh-store WAL switch and the detached post-commit COMMIT. It is nil in
// release binaries, so production always keeps the caller's fallback.
var storeBudgetOverride atomic.Pointer[time.Duration]

// StoreBudget returns the bound a fresh-store WAL switch or a detached
// post-commit COMMIT should use. A test binary that installed
// SetStoreBudgetForTest gets the override; every other caller gets the
// unchanged fallback (the 5s production bound).
func StoreBudget(fallback time.Duration) time.Duration {
	if override := storeBudgetOverride.Load(); override != nil {
		return *override
	}
	return fallback
}

// SetStoreBudgetForTest replaces the fixed store-open and post-commit budget for
// the rest of the process. It panics outside a test binary. The returned restore
// function must run from t.Cleanup; the override is process-global, so a caller
// must not run in parallel with a test that asserts the production bound.
func SetStoreBudgetForTest(budget time.Duration) (restore func()) {
	if !testing.Testing() {
		panic("sqliteguard.SetStoreBudgetForTest called outside a test binary")
	}
	if budget <= 0 {
		panic("sqliteguard.SetStoreBudgetForTest requires a positive budget")
	}
	previous := storeBudgetOverride.Swap(&budget)
	return func() { storeBudgetOverride.Store(previous) }
}
