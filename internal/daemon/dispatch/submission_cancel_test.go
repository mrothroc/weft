package dispatch_test

import (
	"context"
	"strings"
	"testing"
)

// The missing-task branch seals the unused admission and compensates it even
// when the caller's request context is cancelled between the existence read
// and the seal. SealUnused, the follow-up read and journalCompensate all run
// on a detached cleanup context, so the abandon effect still completes.
func TestEnqueueReplayMissingTaskCompensatesCancelledCaller(t *testing.T) {
	d, ss, q := safetyFixture(t)
	probe := d.Hydration.Lifecycle.(*redispatchProbe)
	owner, err := safetyPrepare(t.Context(), d, false, "missing-cancel")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := safetyPrepare(t.Context(), d, false, "missing-cancel")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	probe.missing = true
	probe.onGet = cancel
	out, err := replay.submit(ctx)
	owner.finalize(context.Background())
	replay.finalize(context.Background())
	if out.status != "enqueue_rejected" {
		t.Fatalf("missing-task replay = %+v err=%v, want rejected enqueue", out, err)
	}
	if err == nil || !strings.Contains(err.Error(), "task task not found") {
		t.Fatalf("missing-task replay error = %v, want task-not-found refusal", err)
	}
	if q.count() != 0 {
		t.Fatalf("provider entered for missing task: %d requests", q.count())
	}
	ss.mu.Lock()
	ends := ss.ends
	ss.mu.Unlock()
	if ends != 1 {
		t.Fatalf("cancelled caller aborted compensation: ends=%d", ends)
	}
}
