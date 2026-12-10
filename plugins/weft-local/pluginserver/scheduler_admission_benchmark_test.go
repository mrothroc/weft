package pluginserver

import (
	"fmt"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

// This measures the native frontier -> Service -> durable accepted queue path.
// Each iteration retires its exact accepted run; engines are never started.
func BenchmarkSchedulerProducerAdmission_Fixture(b *testing.B) {
	f := newRedispatchFixture(b)
	h := newSchedulerHostFixture(b, f)
	producer := h.producer(b)
	service := dispatch.NewService(h.deps)
	contract, e := h.backend(b).SchedulerDispatchContract(b.Context())
	if e != nil {
		b.Fatal(e)
	}
	const chunk = 32
	ids := make([]string, 0, chunk)
	seed := func(start int) {
		ids = ids[:0]
		for i := start; i < min(start+chunk, b.N); i++ {
			ids = append(ids, f.createTask(b, fmt.Sprintf("widget-blue-%09d", i)))
		}
	}
	seed(0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i > 0 && i%chunk == 0 {
			b.StopTimer()
			seed(i)
			b.StartTimer()
		}
		if e := producer.Pass(b.Context()); e != nil {
			b.Fatal(e)
		}
		// Frontier ordering is provider-owned; every seeded item must be admitted
		// exactly once regardless of its generated identifier/timestamp tie-break.
		var task, run string
		if e := f.store.DB().QueryRow("SELECT task_id,run_id FROM task_queue WHERE status='pending'").Scan(&task, &run); e != nil {
			b.Fatalf("no durable accepted dispatch: %v", e)
		}
		found := false
		for _, id := range ids {
			if id == task {
				found = true
			}
		}
		if !found || run == "" {
			b.Fatalf("accepted foreign/empty identity task=%s run=%s", task, run)
		}
		if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(b.Context(), h.root); e != nil || n != 1 {
			b.Fatalf("unaccounted accepted admission: %d %v", n, e)
		}
		handled, e := service.CancelSchedulerTask(b.Context(), task)
		if e != nil || !handled {
			b.Fatalf("exact retirement failed: handled=%v err=%v", handled, e)
		}
		if _, e := service.ReconcileScheduler(b.Context(), h.backend(b), contract); e != nil {
			b.Fatal(e)
		}
		if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(b.Context(), h.root); e != nil || n != 0 {
			b.Fatalf("iteration leaked capacity: %d %v", n, e)
		}
		var feedback int
		if e = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_cancel'", run).Scan(&feedback); e != nil || feedback != 1 {
			b.Fatalf("iteration lacks durable cancellation receipt: %d %v", feedback, e)
		}
	}
}
