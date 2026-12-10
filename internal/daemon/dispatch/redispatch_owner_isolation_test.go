package dispatch_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

// A parked resolution owns no SQLite transaction or fixture mutex: the source
// hook runs before the atomic resolver begins its transaction. Independent
// occurrences must be able to progress without waiting for that hook to return.
func TestRedispatchIndependentOccurrenceProgressWhileResolutionBlocked(t *testing.T) {
	service, c, _, path := stripedService(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second) // watchdog only
	defer cancel()
	first, err := service.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task-0", Model: "task-0", AdmissionKey: "progress-first"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer first.FinalizeSession(context.Background())
	r := occurrenceRecord(t, path, "progress-first")
	key := stripeKey(t, r, false)
	second, err := service.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task-1", Model: "task-1", AdmissionKey: key}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer second.FinalizeSession(context.Background())

	entered, release := make(chan struct{}), make(chan struct{})
	var parked atomic.Bool
	c.onResolve = func() {
		if parked.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	firstDone := make(chan error, 1)
	go func() {
		_, err := first.Submit(ctx)
		firstDone <- err
	}()
	defer func() {
		close(release)
		select {
		case err := <-firstDone:
			if err != nil {
				t.Errorf("first request after barrier release: %v", err)
			}
		case <-ctx.Done():
			t.Error("first request did not finish after barrier release:", ctx.Err())
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first request did not reach resolution barrier:", ctx.Err())
	}

	// No sleep or test retry: keep A parked until B returns. These persisted
	// occurrences have different stripes; global serialization exhausts the
	// unchanged five-second wait here.
	started := time.Now()
	result, err := second.Submit(ctx)
	t.Logf("independent request returned after %s while first resolution remained parked", time.Since(started))
	if err != nil {
		t.Fatalf("independent occurrence blocked by parked resolution: %v", err)
	}
	if result.TaskID != "task-1" || result.SessionID != "session-task-1" || result.EscalationID != "pause-1" || result.Status != "redispatched" {
		t.Fatalf("independent occurrence result=%+v", result)
	}
}
