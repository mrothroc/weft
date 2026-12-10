package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_DurableCapacity(t *testing.T) {
	t.Run("outstanding_and_worker_caps", func(t *testing.T) {
		f := newNativeProducerFixture(t)
		ids := map[string]bool{}
		for i := 0; i < 4; i++ {
			ids[f.task("bounded native work")] = false
		}
		for i := 0; i < 3; i++ {
			f.pass(3)
			if n := f.capacity(); n != 3 {
				t.Fatalf("cold outstanding cap=%d want3", n)
			}
			if n := f.count("SELECT count(*) FROM task_queue"); n != 3 {
				t.Fatalf("N+1 escaped cap: queue=%d", n)
			}
		}
		f.pass(2)
		if f.capacity() != 3 || f.count("SELECT count(*) FROM task_queue") != 3 {
			t.Fatal("lower limit evicted or admitted outstanding work")
		}
		cold := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
		slots, err := cold.OutstandingSchedulerCapacity(t.Context(), f.root)
		if err != nil || len(slots) != 3 {
			t.Fatalf("cold slots=%+v %v", slots, err)
		}
		replay, created, err := cold.ReserveSchedulerCapacity(t.Context(), slots[0].Request, 3)
		if err != nil || created || !reflect.DeepEqual(replay, slots[0]) {
			t.Fatalf("active reservation replay changed identity: %+v %v %v", replay, created, err)
		}
		if _, err = cold.RetireSchedulerCapacity(t.Context(), slots[0], admissionstore.SchedulerCapacitySettlement{}); err == nil {
			t.Fatal("missing/elapsed authority evidence retired capacity")
		}
		started := make(chan string, 4)
		release := make(chan struct{}, 4)
		var active, peak atomic.Int32
		engine := nativeProducerEngine(func(ctx context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			started <- l.TaskID
			select {
			case <-release:
				return gate.StageOutput{Data: "native bounded result"}, nil
			case <-ctx.Done():
				return gate.StageOutput{}, ctx.Err()
			}
		})
		cancel, done := f.runWorkers(t, 2, engine)
		mark := func(id string) {
			t.Helper()
			seen, exists := ids[id]
			if !exists || seen {
				t.Fatalf("foreign/duplicate engine task=%s ids=%v", id, ids)
			}
			ids[id] = true
		}
		mark(nativeAwait(t, started))
		mark(nativeAwait(t, started))
		select {
		case id := <-started:
			t.Fatalf("worker cap2 admitted third engine %s", id)
		default:
		}
		if n := f.count("SELECT count(*) FROM task_queue WHERE status='leased'"); n != 2 {
			t.Fatalf("worker active lease cap=%d want2", n)
		}
		f.pass(3)
		if n := f.capacity(); n != 3 {
			t.Fatalf("live workers freed durable quota: %d", n)
		}
		release <- struct{}{}
		nativeAwait(t, f.terminals)
		f.pass(3)
		if n := f.count("SELECT count(*) FROM task_queue"); n != 4 {
			t.Fatalf("retirement did not resume overflow: %d", n)
		}
		mark(nativeAwait(t, started))
		release <- struct{}{}
		release <- struct{}{}
		mark(nativeAwait(t, started))
		release <- struct{}{}
		for i := 0; i < 3; i++ {
			nativeAwait(t, f.terminals)
		}
		cancel()
		if err := nativeAwait(t, done); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		f.pass(3)
		for id, seen := range ids {
			if !seen {
				t.Fatalf("lost overflow task %s", id)
			}
		}
		if peak.Load() != 2 || active.Load() != 0 {
			t.Fatalf("worker concurrency peak=%d residual=%d", peak.Load(), active.Load())
		}
		if n := f.capacity(); n != 0 {
			t.Fatalf("accepted completions did not retire exact quota: %d", n)
		}
		if n := f.count("SELECT count(*) FROM task_queue WHERE status='completed' AND run_attempt=1"); n != 4 {
			t.Fatalf("lost or repeated worker execution=%d", n)
		}
		if n := f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback'"); n != 4 {
			t.Fatalf("wrong feedback cardinality=%d", n)
		}
		if n := f.count("SELECT count(*) FROM work_sessions WHERE status='active'"); n != 0 {
			t.Fatalf("completion leaked sessions=%d", n)
		}
	})
	t.Run("retired_occurrence_needs_fresh_quota", func(t *testing.T) {
		f := newNativeProducerFixture(t)
		f.task("occurrence O")
		var reject atomic.Bool
		reject.Store(true)
		f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
			if method != hostproto.MethodEnqueue || !reject.Load() {
				return next(ctx, method, raw)
			}
			var p hostproto.EnqueueParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			p.RequestDigest = strings.Repeat("f", 64)
			bad, err := json.Marshal(p)
			if err != nil {
				return nil, err
			}
			return next(ctx, method, bad)
		}
		backend := f.deps.Enqueuer.(dispatch.SchedulerBackend)
		contract, err := backend.SchedulerDispatchContract(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		acquire := func(id, scope string) daemonproto.SchedulerLeaseResult {
			t.Helper()
			p := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: id, ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.root, ProducerID: "native-capacity", Window: daemonproto.FrontierWindow{IDs: []string{scope}}}
			p.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = f.deps.AdmissionJournal.ReserveSchedulerCapacity(t.Context(), p, 1); err != nil {
				t.Fatal(err)
			}
			lease, e := backend.AcquireSchedulerLease(t.Context(), p)
			if e != nil || lease.Grant == nil {
				t.Fatalf("grant %+v %v", lease, e)
			}
			return lease
		}
		submit := func(lease daemonproto.SchedulerLeaseResult) (dispatch.EnqueueOutcome, error) {
			t.Helper()
			p, e := dispatch.NewService(f.deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, lease, dispatch.ConfigSnapshot{})
			if e != nil {
				t.Fatal(e)
			}
			defer p.FinalizeSession(t.Context())
			return p.Submit(t.Context())
		}
		first := acquire("native-r1", f.release)
		out, err := submit(first)
		if err == nil || out.SubmissionOutcome != dispatch.SubmissionRejected {
			t.Fatalf("R1 not safely refused: %+v %v", out, err)
		}
		history, err := f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), first.ReservationID)
		if err != nil || history.RetiredAt == nil || history.Settlement == nil {
			t.Fatalf("R1 history %+v %v", history, err)
		}
		other := f.create("releases", map[string]any{"project_id": f.project, "name": "competing frontier", "status": "in_progress"})
		f.create("tasks", map[string]any{"project_id": f.project, "release_id": other, "name": "occurrence B", "release_addition_approved_by": "fixture operator", "release_addition_reason": "seed task for active scheduler frontier"})
		b := acquire("native-rb", other)
		blocked := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: "native-r2", ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.root, ProducerID: "native-capacity", Window: daemonproto.FrontierWindow{IDs: []string{f.release}}}
		blocked.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(blocked)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).ReserveSchedulerCapacity(t.Context(), blocked, 1); !errors.Is(err, admissionstore.ErrSchedulerCapacity) {
			t.Fatalf("O borrowed retired R1 while B owns quota: %v", err)
		}
		if _, err = f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), blocked.ReservationID); !errors.Is(err, admissionstore.ErrNotFound) {
			t.Fatalf("blocked R2 became durable: %v", err)
		}
		if _, err = submit(b); err == nil {
			t.Fatal("B was not refused")
		}
		second := acquire("native-r2", f.release)
		if second.OccurrenceID != first.OccurrenceID || second.AdmissionKey != first.AdmissionKey || second.Grant.Acquisition == first.Grant.Acquisition {
			t.Fatalf("retry identity drift: first=%+v second=%+v", first, second)
		}
		reject.Store(false)
		accepted, err := submit(second)
		if err != nil || accepted.RunID == out.RunID || accepted.SubmissionOutcome != dispatch.SubmissionAccepted {
			t.Fatalf("R2 not fresh accepted candidate: %+v %v", accepted, err)
		}
		current, err := f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), second.ReservationID)
		if err != nil || current.RetiredAt != nil || current.RunID != accepted.RunID {
			t.Fatalf("R2 attachment %+v %v", current, err)
		}
		if _, err = admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).RetireSchedulerCapacity(t.Context(), history, *history.Settlement); err != nil {
			t.Fatal(err)
		}
		after, err := f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), second.ReservationID)
		if err != nil || !reflect.DeepEqual(after, current) {
			t.Fatalf("late R1 retired/mutated R2: %+v %v", after, err)
		}
		old, err := f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), first.ReservationID)
		if err != nil || !reflect.DeepEqual(old, history) {
			t.Fatalf("R1 reactivated/history changed: %+v %v", old, err)
		}
	})
	t.Run("last_slot_two_connections", func(t *testing.T) {
		f := newNativeProducerFixture(t)
		backend := f.deps.Enqueuer.(dispatch.SchedulerBackend)
		contract, err := backend.SchedulerDispatchContract(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		var joined sync.WaitGroup
		for _, id := range []string{"writer-a", "writer-b"} {
			p := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: id, ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.root, ProducerID: "native-writer", Window: daemonproto.FrontierWindow{IDs: []string{f.release}}}
			p.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(p)
			if err != nil {
				t.Fatal(err)
			}
			joined.Add(1)
			go func() {
				defer joined.Done()
				<-start
				_, _, e := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).ReserveSchedulerCapacity(t.Context(), p, 1)
				results <- e
			}()
		}
		close(start)
		joined.Wait()
		close(results)
		won, blocked := 0, 0
		for e := range results {
			switch {
			case e == nil:
				won++
			case errors.Is(e, admissionstore.ErrSchedulerCapacity):
				blocked++
			default:
				t.Fatal(e)
			}
		}
		if won != 1 || blocked != 1 || f.capacity() != 1 {
			t.Fatalf("last-slot writers won=%d blocked=%d count=%d", won, blocked, f.capacity())
		}
	})

}
