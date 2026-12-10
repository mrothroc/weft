package session

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// ExecutionActivity is host-local detector exclusion, not lease authority. Each
// decrement retires only its own hold, including overlapping raw executions.
type ExecutionActivity struct {
	gate   chan struct{}
	counts map[string]int
}

func NewExecutionActivity() *ExecutionActivity {
	return &ExecutionActivity{gate: make(chan struct{}, 1), counts: make(map[string]int)}
}
func (a *ExecutionActivity) Lock(ctx context.Context) error {
	select {
	case a.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (a *ExecutionActivity) Unlock() { <-a.gate }
func (a *ExecutionActivity) RetainLocked(task string) func() {
	a.counts[task]++
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = a.Lock(context.Background())
			defer a.Unlock()
			if a.counts[task] <= 1 {
				delete(a.counts, task)
			} else {
				a.counts[task]--
			}
		})
	}
}

// Retain protects raw startup before Execute returns, and lasts through actual
// source EOF. Cancellation and synthetic pipeline completion are not EOF.
func (a *ExecutionActivity) Retain(task string) func() {
	_ = a.Lock(context.Background())
	defer a.Unlock()
	return a.RetainLocked(task)
}

// Active observes conservative local execution bookkeeping for diagnostics/tests.
func (a *ExecutionActivity) Active(task string) bool {
	_ = a.Lock(context.Background())
	defer a.Unlock()
	return a.counts[task] > 0
}

// Count reports outstanding local holds without conferring release authority.
func (a *ExecutionActivity) Count(task string) int {
	_ = a.Lock(context.Background())
	defer a.Unlock()
	return a.counts[task]
}

// ActiveLocked is used only while holding admission exclusion.
func (a *ExecutionActivity) ActiveLocked(task string) bool { return a.counts[task] > 0 }

// TaskLister queries the storage layer for claimed tasks whose claimed_at
// predates the given cutoff. When set on TimeoutDetector, the DB-level
// query replaces the in-memory session scan (O(timed-out) instead of
// O(all active sessions)), and also catches orphaned claims after daemon
// restart when sessions are no longer in memory.
type TaskLister interface {
	ListTimedOutTasks(ctx context.Context, claimedBefore time.Time) ([]string, error)
}

// TimeoutDetector recovers old durable orphan claims when a TaskLister is set.
// It never removes local sessions in that mode. Without a lister it retains the
// generic progress-timeout tracker behavior used by standalone callers.
type TimeoutDetector struct {
	tracker      *Tracker
	taskLister   TaskLister // optional; when set, DB scan replaces in-memory scan
	timeout      time.Duration
	scanInterval time.Duration
	onTimeout    func(ctx context.Context, taskID string) error
}

// NewTimeoutDetector creates a timeout detector that scans the tracker
// for sessions older than timeout, checking every scanInterval.
// The onTimeout callback receives the scan context for each timed-out session
// and releases the task claim (e.g., update the task status back to claimable).
func NewTimeoutDetector(
	tracker *Tracker,
	timeout, scanInterval time.Duration,
	onTimeout func(ctx context.Context, taskID string) error,
) *TimeoutDetector {
	return &TimeoutDetector{
		tracker:      tracker,
		timeout:      timeout,
		scanInterval: scanInterval,
		onTimeout:    onTimeout,
	}
}

// SetTaskLister sets an optional storage-backed task lister. When set,
// CheckOnce queries the database for claimed tasks older than the timeout
// instead of scanning all in-memory sessions. Current local sessions are skipped. This is O(timed-out tasks)
// instead of O(all active sessions) and also recovers orphaned claims
// after daemon restart.
func (td *TimeoutDetector) SetTaskLister(tl TaskLister) {
	td.taskLister = tl
}

// Run starts the background timeout scanner. It blocks until ctx is cancelled.
func (td *TimeoutDetector) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	td.CheckOnceContext(ctx)
	ticker := time.NewTicker(td.scanInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			td.CheckOnceContext(ctx)
		}
	}
}

// CheckOnce is a Background-rooted convenience wrapper for synchronous or
// one-shot use. Run uses CheckOnceContext to propagate daemon shutdown.
func (td *TimeoutDetector) CheckOnce() []string {
	return td.CheckOnceContext(context.Background())
}

// CheckOnceContext performs one scan and returns successfully reconciled IDs.
// DB mode skips local sessions and never removes them, including after a callback.
// Generic no-lister mode retains progress-timeout session cleanup.
//
// When a TaskLister is set, the scan queries the database for claimed tasks
// older than the timeout (O(timed-out) instead of O(all active sessions)).
// This also catches orphaned claims from prior daemon instances. The task
// lister receives a 10-second bounded child context, while onTimeout receives
// the parent scan context so release observes daemon shutdown without inheriting
// the query deadline.
func (td *TimeoutDetector) CheckOnceContext(ctx context.Context) []string {
	if td.taskLister != nil {
		return td.checkOnceDB(ctx)
	}
	return td.checkOnceInMemory(ctx)
}

// checkOnceDB queries the storage layer for timed-out claimed tasks.
func (td *TimeoutDetector) checkOnceDB(ctx context.Context) []string {
	cutoff := time.Now().Add(-td.timeout)
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	taskIDs, err := td.taskLister.ListTimedOutTasks(qctx, cutoff)
	if err != nil {
		slog.Warn("timeout detector: DB query failed; recovery deferred", "error", err)
		return nil
	}

	if len(taskIDs) == 0 {
		return nil
	}

	var timedOut []string
	for _, taskID := range taskIDs {
		if ctx.Err() != nil {
			break
		}
		if td.tracker.GetSession(taskID) != nil {
			continue
		}
		if err := td.onTimeout(ctx, taskID); err != nil {
			slog.Debug("timeout recovery deferred", "task_id", taskID, "error", err)
			continue
		}
		// Orphan recovery owns no local session. A new dispatch may have
		// registered one after the callback released admission exclusion.
		timedOut = append(timedOut, taskID)
	}
	return timedOut
}

// checkOnceInMemory scans the in-memory session tracker (original behavior).
func (td *TimeoutDetector) checkOnceInMemory(ctx context.Context) []string {
	cutoff := time.Now().Add(-td.timeout)
	stale := td.tracker.StaleSessionsSince(cutoff)

	if len(stale) == 0 {
		return nil
	}

	var timedOut []string
	for _, s := range stale {
		if err := td.onTimeout(ctx, s.TaskID); err != nil {
			slog.Error("timeout handler failed", "task_id", s.TaskID, "error", err)
		}
		td.tracker.EndSession(s.TaskID)
		timedOut = append(timedOut, s.TaskID)
	}

	return timedOut
}
