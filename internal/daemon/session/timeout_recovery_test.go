package session

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSchedulerTimeout_DBFailureDoesNotReleaseLiveTracker(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("live", "executor")
	tr.mu.Lock()
	tr.sessions["live"].LastProgress = time.Now().Add(-time.Hour)
	tr.mu.Unlock()
	calls := 0
	td := NewTimeoutDetector(tr, time.Second, time.Second, func(context.Context, string) error { calls++; return nil })
	td.SetTaskLister(&mockTaskLister{err: errors.New("store unavailable")})
	if got := td.CheckOnce(); len(got) != 0 || calls != 0 || tr.GetSession("live") == nil {
		t.Fatalf("failed closed: recovered=%v calls=%d session=%v", got, calls, tr.GetSession("live"))
	}
}

func TestSchedulerTimeout_RecoveryPreservesNewSession(t *testing.T) {
	tr := NewTracker()
	td := NewTimeoutDetector(tr, time.Second, time.Second, func(_ context.Context, id string) error {
		tr.StartSessionWithID(id, "new executor", "successor")
		return nil
	})
	td.SetTaskLister(&mockTaskLister{taskIDs: []string{"orphan"}})
	if got := td.CheckOnce(); len(got) != 1 {
		t.Fatalf("recovered=%v", got)
	}
	if s := tr.GetSession("orphan"); s == nil || s.SessionID != "successor" {
		t.Fatalf("orphan recovery deleted successor: %+v", s)
	}
}

func TestSchedulerTimeout_DBPathSkipsLiveAndFailed(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("live", "executor")
	td := NewTimeoutDetector(tr, time.Second, time.Second, func(_ context.Context, id string) error {
		if id == "live" {
			t.Error("released a live session")
		}
		return errors.New("write refused")
	})
	td.SetTaskLister(&mockTaskLister{taskIDs: []string{"live", "orphan"}})
	if got := td.CheckOnce(); len(got) != 0 {
		t.Fatalf("failed/skipped tasks counted recovered: %v", got)
	}
	if tr.GetSession("live") == nil {
		t.Fatal("removed live session")
	}
}

func TestSchedulerTimeout_InitialPassAndCadence(t *testing.T) {
	for _, interval := range []time.Duration{time.Hour, 20 * time.Millisecond} {
		t.Run(interval.String(), func(t *testing.T) {
			called := make(chan struct{}, 4)
			td := NewTimeoutDetector(NewTracker(), time.Second, interval, func(context.Context, string) error { called <- struct{}{}; return nil })
			td.SetTaskLister(&mockTaskLister{taskIDs: []string{"orphan"}})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { td.Run(ctx); close(done) }()
			defer func() { cancel(); <-done }()
			n := 1
			if interval < time.Second {
				n = 2
			}
			for i := 0; i < n; i++ {
				select {
				case <-called:
				case <-time.After(time.Second):
					t.Fatal("initial/cadence scan absent")
				}
			}
		})
	}
}
