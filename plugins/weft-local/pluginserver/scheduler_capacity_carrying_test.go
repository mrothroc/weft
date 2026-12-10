package pluginserver

import (
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestSchedulerProducer_DurableCapacity(t *testing.T) {
	f := newRedispatchFixture(t)
	ids := map[string]bool{}
	for i := 0; i < 3; i++ {
		ids[f.createTask(t, fmt.Sprintf("bounded carrying task %d", i))] = false
	}
	h := newSchedulerHostFixture(t, f)
	pass := func() {
		t.Helper()
		p, e := daemon.NewProducer(daemon.Config{MaxConcurrent: 2, DispatchInterval: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: h.backend(t), Scope: weftlocal.NewSDLCScopeProvider(f.store)})
		if e != nil {
			t.Fatal(e)
		}
		if e = p.Pass(t.Context()); e != nil {
			t.Fatal(e)
		}
	}
	pass()
	for repeat := 0; repeat < 3; repeat++ {
		pass() // a fresh producer and Service must see the durable cap, not empty maps.
		var queued int
		if e := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE status='pending'").Scan(&queued); e != nil || queued != 2 {
			t.Fatalf("N+1 escaped cap or dropped admitted work: pending=%d err=%v", queued, e)
		}
		if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 2 {
			t.Fatalf("cold durable capacity=%d err=%v", n, e)
		}
	}
	for completed := 0; completed < 3; completed++ {
		backend, lease := schedulerHostWorker(t, f)
		if done, exists := ids[lease.TaskID]; !exists || done {
			t.Fatalf("foreign or repeated execution: task=%s ids=%v", lease.TaskID, ids)
		}
		b := &schedulerExecutionBridge{b: backend}
		engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'bounded worker output'\n")
		if _, e := schedulerRunLease(t.Context(), schedulerExecutionRunner(t, b, engine, nil, h.root), b, lease); e != nil {
			t.Fatal(e)
		}
		if len(record.quests) != 1 {
			t.Fatalf("worker executed %d times", len(record.quests))
		}
		ids[lease.TaskID] = true
		pass()
		var receipts int
		if e := f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback'").Scan(&receipts); e != nil || receipts != completed+1 {
			t.Fatalf("wrong linked outcome count=%d err=%v", receipts, e)
		}
	}
	for id, done := range ids {
		if !done {
			t.Fatalf("overflow task lost: %s", id)
		}
		f.assertLifecycle(t, id, "completed", "")
	}
	if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 0 {
		t.Fatalf("final capacity=%d err=%v", n, e)
	}
	var bad int
	if e := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE status!='completed' OR run_attempt!=1").Scan(&bad); e != nil || bad != 0 {
		t.Fatalf("capacity pressure failed or repeated work: count=%d err=%v", bad, e)
	}
}
