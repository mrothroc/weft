package session

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"
)

func TestSessionTimeout_DetectsStale(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-stale", "claude")

	// Backdate the session's LastProgress to make it stale.
	tr.mu.Lock()
	tr.sessions["task-stale"].LastProgress = time.Now().Add(-100 * time.Millisecond)
	tr.mu.Unlock()

	var released []string
	var mu sync.Mutex
	onTimeout := func(_ context.Context, taskID string) error {
		mu.Lock()
		released = append(released, taskID)
		mu.Unlock()
		return nil
	}

	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, onTimeout)
	timedOut := td.CheckOnce()

	if len(timedOut) != 1 || timedOut[0] != "task-stale" {
		t.Errorf("CheckOnce() = %v, want [task-stale]", timedOut)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(released) != 1 || released[0] != "task-stale" {
		t.Errorf("onTimeout called with %v, want [task-stale]", released)
	}

	// Session should be ended after timeout.
	if s := tr.GetSession("task-stale"); s != nil {
		t.Error("stale session still exists after timeout")
	}
}

func TestSessionTimeout_ActiveNotAffected(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-active", "claude")
	// This session just started, LastProgress is now -- not stale.

	onTimeout := func(_ context.Context, taskID string) error {
		t.Errorf("onTimeout called for active task %q", taskID)
		return nil
	}

	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, onTimeout)
	timedOut := td.CheckOnce()

	if len(timedOut) != 0 {
		t.Errorf("CheckOnce() = %v, want empty", timedOut)
	}

	if s := tr.GetSession("task-active"); s == nil {
		t.Error("active session was incorrectly removed")
	}
}

func TestSessionTimeout_ClaimReleased(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-stale-1", "claude")
	tr.StartSession("task-stale-2", "codex")
	tr.StartSession("task-active", "claude")

	// Backdate only the stale sessions.
	tr.mu.Lock()
	tr.sessions["task-stale-1"].LastProgress = time.Now().Add(-200 * time.Millisecond)
	tr.sessions["task-stale-2"].LastProgress = time.Now().Add(-200 * time.Millisecond)
	tr.mu.Unlock()

	var released []string
	var mu sync.Mutex
	onTimeout := func(_ context.Context, taskID string) error {
		mu.Lock()
		released = append(released, taskID)
		mu.Unlock()
		return nil
	}

	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, onTimeout)
	timedOut := td.CheckOnce()

	sort.Strings(timedOut)
	if len(timedOut) != 2 {
		t.Fatalf("CheckOnce() = %v, want 2 stale tasks", timedOut)
	}
	if timedOut[0] != "task-stale-1" || timedOut[1] != "task-stale-2" {
		t.Errorf("CheckOnce() = %v, want [task-stale-1 task-stale-2]", timedOut)
	}

	// Verify claims were released via callback.
	mu.Lock()
	sort.Strings(released)
	mu.Unlock()
	if len(released) != 2 || released[0] != "task-stale-1" || released[1] != "task-stale-2" {
		t.Errorf("onTimeout called with %v, want [task-stale-1 task-stale-2]", released)
	}

	// Active session should still be present.
	if s := tr.GetSession("task-active"); s == nil {
		t.Error("active session was incorrectly removed")
	}
}

func TestSessionTimeout_TaskReturnedToPool(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-fail", "claude")

	tr.mu.Lock()
	tr.sessions["task-fail"].LastProgress = time.Now().Add(-100 * time.Millisecond)
	tr.mu.Unlock()

	onTimeout := func(_ context.Context, taskID string) error {
		return context.DeadlineExceeded // simulate a failure
	}

	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, onTimeout)
	timedOut := td.CheckOnce()

	// Even if the callback errors, the task should still be reported as timed out.
	if len(timedOut) != 1 || timedOut[0] != "task-fail" {
		t.Errorf("CheckOnce() = %v, want [task-fail]", timedOut)
	}

	// Session should still be ended even if callback fails, to avoid retry storms.
	// This means the task is returned to the pool (session removed).
	if s := tr.GetSession("task-fail"); s != nil {
		t.Error("session still exists after timeout -- task not returned to pool")
	}
}

func TestSessionTimeout_ConfigurableTimeout(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-1", "claude")

	// Backdate by 30ms.
	tr.mu.Lock()
	tr.sessions["task-1"].LastProgress = time.Now().Add(-30 * time.Millisecond)
	tr.mu.Unlock()

	noop := func(context.Context, string) error { return nil }

	// With a 50ms timeout, the 30ms-old session is NOT stale.
	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, noop)
	timedOut := td.CheckOnce()
	if len(timedOut) != 0 {
		t.Errorf("50ms timeout: CheckOnce() = %v, want empty (session is 30ms old)", timedOut)
	}

	// With a 20ms timeout, the 30ms-old session IS stale.
	td2 := NewTimeoutDetector(tr, 20*time.Millisecond, 10*time.Millisecond, noop)
	timedOut2 := td2.CheckOnce()
	if len(timedOut2) != 1 {
		t.Errorf("20ms timeout: CheckOnce() = %v, want 1 stale task", timedOut2)
	}
}

func TestSessionTimeout_BackgroundScan(t *testing.T) {
	tr := NewTracker()

	var mu sync.Mutex
	var released []string
	onTimeout := func(_ context.Context, taskID string) error {
		mu.Lock()
		released = append(released, taskID)
		mu.Unlock()
		return nil
	}

	td := NewTimeoutDetector(tr, 30*time.Millisecond, 10*time.Millisecond, onTimeout)

	ctx, cancel := context.WithCancel(context.Background())

	// Start the background scanner.
	done := make(chan struct{})
	go func() {
		td.Run(ctx)
		close(done)
	}()

	// Start a session, then let it go stale.
	tr.StartSession("task-bg", "claude")
	tr.mu.Lock()
	tr.sessions["task-bg"].LastProgress = time.Now().Add(-50 * time.Millisecond)
	tr.mu.Unlock()

	// Wait for the scanner to detect it.
	deadline := time.After(500 * time.Millisecond)
	for {
		mu.Lock()
		found := len(released) > 0
		mu.Unlock()
		if found {
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for background scanner to detect stale session")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	mu.Lock()
	if released[0] != "task-bg" {
		t.Errorf("released = %v, want [task-bg]", released)
	}
	mu.Unlock()

	// Cancel context and wait for Run to return.
	cancel()
	select {
	case <-done:
		// ok
	case <-time.After(time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
}

// mockTaskLister implements TaskLister for testing.
type mockTaskLister struct {
	taskIDs []string
	err     error
	called  bool
}

func (m *mockTaskLister) ListTimedOutTasks(_ context.Context, _ time.Time) ([]string, error) {
	m.called = true
	return m.taskIDs, m.err
}

type timeoutContextKey string

type capturingTaskLister struct {
	mu            sync.Mutex
	taskIDs       []string
	err           error
	useContextErr bool
	called        bool
	seen          context.Context
	sawCancelled  bool
}

func (c *capturingTaskLister) ListTimedOutTasks(ctx context.Context, _ time.Time) ([]string, error) {
	c.mu.Lock()
	c.called = true
	c.seen = ctx
	c.sawCancelled = ctx.Err() != nil
	c.mu.Unlock()

	if c.useContextErr {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if c.err != nil {
		return nil, c.err
	}
	return c.taskIDs, nil
}

func (c *capturingTaskLister) wasCalled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.called
}

func (c *capturingTaskLister) seenContext() context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen
}

func (c *capturingTaskLister) sawCancelledContext() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sawCancelled
}

func TestSessionTimeout_DBPath(t *testing.T) {
	tr := NewTracker()
	// Start a session so EndSession has something to clean up.
	tr.StartSession("db-task-1", "claude")

	var released []string
	onTimeout := func(_ context.Context, taskID string) error {
		released = append(released, taskID)
		return nil
	}

	lister := &mockTaskLister{taskIDs: []string{"db-task-1", "db-task-2"}}

	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, onTimeout)
	td.SetTaskLister(lister)

	timedOut := td.CheckOnce()

	if !lister.called {
		t.Error("TaskLister.ListTimedOutTasks was not called")
	}
	if len(timedOut) != 1 {
		t.Fatalf("CheckOnce() = %v, want 1 orphan", timedOut)
	}
	if timedOut[0] != "db-task-2" {
		t.Errorf("CheckOnce() = %v, want [db-task-2]", timedOut)
	}
	if len(released) != 1 {
		t.Errorf("onTimeout called %d times, want 1", len(released))
	}
	// Current execution is not an orphan.
	if s := tr.GetSession("db-task-1"); s == nil {
		t.Error("session for db-task-1 removed by DB recovery")
	}
}

func TestSessionTimeout_DBPathDefersOnError(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("fallback-task", "claude")

	// Backdate to make it stale for in-memory fallback.
	tr.mu.Lock()
	tr.sessions["fallback-task"].LastProgress = time.Now().Add(-100 * time.Millisecond)
	tr.mu.Unlock()

	var released []string
	onTimeout := func(_ context.Context, taskID string) error {
		released = append(released, taskID)
		return nil
	}

	lister := &mockTaskLister{err: context.DeadlineExceeded}

	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, onTimeout)
	td.SetTaskLister(lister)

	timedOut := td.CheckOnce()

	if !lister.called {
		t.Error("TaskLister.ListTimedOutTasks was not called")
	}
	// A failed DB query must not release in-memory executions.
	if len(timedOut) != 0 {
		t.Errorf("CheckOnce() = %v, want no recovery on lister failure", timedOut)
	}
}

func TestSessionTimeout_DBPathEmpty(t *testing.T) {
	tr := NewTracker()

	onTimeout := func(_ context.Context, taskID string) error {
		t.Errorf("onTimeout called for %q, expected no calls", taskID)
		return nil
	}

	lister := &mockTaskLister{taskIDs: nil}

	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, onTimeout)
	td.SetTaskLister(lister)

	timedOut := td.CheckOnce()

	if len(timedOut) != 0 {
		t.Errorf("CheckOnce() = %v, want empty", timedOut)
	}
}

func TestSessionTimeout_ContextPropagatesToTaskLister(t *testing.T) {
	tr := NewTracker()
	lister := &capturingTaskLister{}
	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, func(context.Context, string) error {
		return nil
	})
	td.SetTaskLister(lister)

	key := timeoutContextKey("trace")
	want := "parent-value"
	parent := context.WithValue(context.Background(), key, want)
	before := time.Now()

	td.CheckOnceContext(parent)

	if !lister.wasCalled() {
		t.Fatal("TaskLister.ListTimedOutTasks was not called")
	}
	qctx := lister.seenContext()
	if qctx == nil {
		t.Fatal("TaskLister saw nil context")
	}
	deadline, ok := qctx.Deadline()
	if !ok {
		t.Fatal("TaskLister context has no deadline; want 10s bounded query context")
	}
	if deadline.Before(before.Add(9*time.Second)) || deadline.After(before.Add(11*time.Second)) {
		t.Fatalf("TaskLister deadline = %v, want roughly 10s from CheckOnceContext start", deadline)
	}
	if got := qctx.Value(key); got != want {
		t.Fatalf("TaskLister context value = %v, want %q", got, want)
	}
}

func TestSessionTimeout_CancelledParentObservedByLister(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("fallback-cancelled", "claude")

	tr.mu.Lock()
	tr.sessions["fallback-cancelled"].LastProgress = time.Now().Add(-100 * time.Millisecond)
	tr.mu.Unlock()

	lister := &capturingTaskLister{useContextErr: true}
	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, func(context.Context, string) error {
		return nil
	})
	td.SetTaskLister(lister)

	parent, cancel := context.WithCancel(context.Background())
	cancel()

	timedOut := td.CheckOnceContext(parent)

	if !lister.wasCalled() {
		t.Fatal("TaskLister.ListTimedOutTasks was not called")
	}
	if !lister.sawCancelledContext() {
		t.Fatal("TaskLister did not observe the cancelled parent-derived context")
	}
	// Cancellation is a failed query, not authority to release a local session.
	if len(timedOut) != 0 {
		t.Fatalf("CheckOnceContext() = %v, want no recovery after cancellation", timedOut)
	}
}

func TestSessionTimeout_OnTimeoutReceivesParentContext(t *testing.T) {
	tr := NewTracker()
	lister := &capturingTaskLister{taskIDs: []string{"db-task"}}

	key := timeoutContextKey("release")
	want := "release-value"
	parent := context.WithValue(context.Background(), key, want)
	var called bool
	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, func(ctx context.Context, taskID string) error {
		called = true
		if taskID != "db-task" {
			t.Errorf("taskID = %q, want db-task", taskID)
		}
		if got := ctx.Value(key); got != want {
			t.Errorf("onTimeout context value = %v, want %q", got, want)
		}
		if _, ok := ctx.Deadline(); ok {
			t.Error("onTimeout received the query deadline; want parent context without deadline")
		}
		return nil
	})
	td.SetTaskLister(lister)

	timedOut := td.CheckOnceContext(parent)

	if !called {
		t.Fatal("onTimeout was not called")
	}
	if len(timedOut) != 1 || timedOut[0] != "db-task" {
		t.Fatalf("CheckOnceContext() = %v, want [db-task]", timedOut)
	}
}

func TestSessionTimeout_CheckOnceBackgroundCompat(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("compat-task", "claude")

	tr.mu.Lock()
	tr.sessions["compat-task"].LastProgress = time.Now().Add(-100 * time.Millisecond)
	tr.mu.Unlock()

	var sawCallback bool
	td := NewTimeoutDetector(tr, 50*time.Millisecond, 10*time.Millisecond, func(ctx context.Context, taskID string) error {
		sawCallback = true
		if taskID != "compat-task" {
			t.Errorf("taskID = %q, want compat-task", taskID)
		}
		if _, ok := ctx.Deadline(); ok {
			t.Error("CheckOnce callback context has a deadline; want Background-rooted wrapper")
		}
		if err := ctx.Err(); err != nil {
			t.Errorf("CheckOnce callback context err = %v, want nil", err)
		}
		return nil
	})

	timedOut := td.CheckOnce()

	if !sawCallback {
		t.Fatal("onTimeout was not called")
	}
	if len(timedOut) != 1 || timedOut[0] != "compat-task" {
		t.Fatalf("CheckOnce() = %v, want [compat-task]", timedOut)
	}
}

func TestSessionTimeout_StopsOnCancel(t *testing.T) {
	tr := NewTracker()
	noop := func(context.Context, string) error { return nil }
	td := NewTimeoutDetector(tr, time.Minute, 10*time.Millisecond, noop)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		td.Run(ctx)
		close(done)
	}()

	// Cancel immediately.
	cancel()

	select {
	case <-done:
		// ok -- Run returned promptly
	case <-time.After(time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
}
