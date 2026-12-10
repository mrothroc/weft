package pluginserver

import (
	"context"
	"encoding/json"
	"testing"

	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

type schedulerPanicHydrator struct{}

func (schedulerPanicHydrator) Hydrate(context.Context, map[string]any) (*executor.Quest, error) {
	panic("preparation panic")
}

func TestSchedulerProducer_PanicPreparationCleanup(t *testing.T) {
	for _, phase := range []string{"hydration", "transfer_possible", "accepted_enqueue"} {
		t.Run(phase, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "producer panic ownership")
			h := newSchedulerHostFixture(t, f)
			if phase == "hydration" {
				h.deps.Hydration.Hydrator = schedulerPanicHydrator{}
			}
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
				if phase == "transfer_possible" && schedulerOwnershipTransfer(t, method, p) {
					panic("transfer panic")
				}
				r, e := h.registry.HandleRequest(ctx, "panic-cleanup", "daemon", method, p)
				if phase == "accepted_enqueue" && method == hostproto.MethodEnqueue && e == nil {
					panic("enqueue panic")
				}
				return r, schedulerResponseEvidence(e)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			var caught any
			func() {
				defer func() { caught = recover() }()
				if e := h.producer(t).Pass(t.Context()); e != nil {
					t.Errorf("returned before panic boundary: %v", e)
				}
			}()
			if caught == nil {
				t.Fatal("panic boundary not reached")
			}
			slots, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if e != nil {
				t.Fatal(e)
			}
			var queued, active int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil {
				t.Fatal(e)
			}
			if e = f.store.DB().QueryRow("SELECT count(*) FROM work_sessions WHERE task_id=? AND status='active'", task).Scan(&active); e != nil {
				t.Fatal(e)
			}
			if phase == "hydration" {
				if len(slots) != 0 || queued != 0 || active != 0 {
					t.Fatalf("pre-Send panic stranded ownership: slots=%d queue=%d sessions=%d", len(slots), queued, active)
				}
				f.assertLifecycle(t, task, "todo", "")
				return
			}
			if len(slots) != 1 || slots[0].RunID == "" {
				t.Fatalf("possible exposure discarded durable ownership: %+v", slots)
			}
			old := slots[0]
			want := 0
			if phase == "accepted_enqueue" {
				want = 1
			}
			if queued != want {
				t.Fatalf("panic queue facts changed: %d want=%d", queued, want)
			}
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if e = cold.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=?", task, old.RunID, old.ProviderAdmissionKey).Scan(&queued); e != nil || queued != 1 {
				t.Fatalf("panic recovery rotated/duplicated identity: %d %v", queued, e)
			}
		})
	}
}
