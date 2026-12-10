// Package fixturephase schedules test fixture workers on a shared cadence.
package fixturephase

import (
	"context"
	"fmt"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

// Cadence is the existing short-lease fixture heartbeat interval.
const Cadence = 250 * time.Millisecond

// StoreWriterWait is the longest one provider store write may wait for the
// writer lock: the weft-local SQLite busy_timeout. A weft-local store test pins
// this value to the pragma the store actually sets.
const StoreWriterWait = 5 * time.Second

// LeaseTTL is the real-time lease the worker-hardening provider fixture grants.
// Renewals never overlap, and each re-anchors expiry when it acquires the store
// writer, so a lease survives only if two consecutive renewals, each allowed to
// wait StoreWriterWait, plus one Cadence fit inside it. The extra 100 ms covers
// the worker's renewal margin, which never exceeds that. Production leases last
// minutes, so store latency never approaches them; a fixed-seconds fixture lease
// expired on a loaded three-CPU Linux gate host.
const LeaseTTL = 2*StoreWriterWait + Cadence + 100*time.Millisecond

// RenewalWindow is how long the real-clock renewal companion keeps renewing:
// three fixture leases, so the initial deadline is outlived by more than two
// lease lifetimes before its multi-lease evidence check.
const RenewalWindow = 3 * LeaseTTL

// ScenarioWorkBudget is the execution time a worker-hardening scenario task
// needs outside RenewalWindow: setup, the arm's own races and checks, and
// teardown. It is the whole one-minute budget those tasks had when the renewal
// window was 12 s, kept so lengthening the lease never eats into it.
const ScenarioWorkBudget = time.Minute

// ScenarioExecutionTimeout is the execution timeout seeded on the shared
// worker-hardening scenario tasks, which stay leased through RenewalWindow.
const ScenarioExecutionTimeout = RenewalWindow + ScenarioWorkBudget

// Offset returns the phase for a worker's stable index in its cohort.
func Offset(cadence time.Duration, index, workers int) time.Duration {
	return cadence * time.Duration(index) / time.Duration(workers)
}

// Next returns the first slot strictly after now, for an already phased start.
func Next(start time.Time, cadence time.Duration, now time.Time) time.Time {
	if now.Before(start) {
		return start
	}
	return start.Add((now.Sub(start)/cadence + 1) * cadence)
}

// Wait admits the action at target, unless its context was canceled first.
func Wait(ctx context.Context, target time.Time) error {
	if delay := time.Until(target); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	return ctx.Err()
}

// First records only the first forwarding from a worker's periodic loop.
// Schedule is called before the loop starts, and Observe is called by that loop.
type First struct {
	target time.Time
}

func (f *First) Schedule(target time.Time) {
	f.target = target
}

func (f *First) Observe(log func(...any), arm, kind string, index int) {
	if f.target.IsZero() {
		return
	}
	actual := time.Now()
	target := f.target
	f.target = time.Time{}
	log(fmt.Sprintf("WH_PHASE arm=%s kind=%s worker=%d target=%s actual=%s lag=%s", arm, kind, index,
		timefmt.Format(target), timefmt.Format(actual), actual.Sub(target)))
}
