package daemoncontract_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_RetiredOccurrenceReentry(t *testing.T) {
	f := newNativeProducerFixture(t)
	o := f.task("producer occurrence O")
	var reject atomic.Bool
	reject.Store(true)
	var acquires atomic.Int32
	var mu sync.Mutex
	var first daemonproto.SchedulerLeaseResult
	f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if method == daemonproto.MethodSchedulerLease {
			var p daemonproto.SchedulerLeaseParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p.Action == "acquire" {
				acquires.Add(1)
			}
			result, err := next(ctx, method, raw)
			if err == nil && p.Action == "acquire" {
				lease, e := daemonproto.DecodeSchedulerLeaseResult(result)
				if e != nil {
					return nil, e
				}
				if lease.Grant != nil && lease.Grant.Item.Key == o {
					mu.Lock()
					if first.ReservationID == "" {
						first = lease
					}
					mu.Unlock()
				}
			}
			return result, err
		}
		if method == hostproto.MethodEnqueue && reject.Load() {
			var p hostproto.EnqueueParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			p.RequestDigest = strings.Repeat("f", 64)
			damaged, err := json.Marshal(p)
			if err != nil {
				return nil, err
			}
			return next(ctx, method, damaged)
		}
		return next(ctx, method, raw)
	}
	producer := func(release string) *daemon.Producer {
		t.Helper()
		events := []string{}
		deps := f.deps
		deps.AdmissionJournal = admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
		p, err := daemon.NewProducer(daemon.Config{MaxConcurrent: 1, DispatchInterval: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(deps), Backend: deps.Enqueuer.(dispatch.SchedulerBackend), Scope: &producerScope{ids: []string{release}, events: &events}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := producer(f.release).Pass(t.Context()); err == nil {
		t.Fatal("first O candidate not refused")
	}
	mu.Lock()
	r1Lease := first
	mu.Unlock()
	history, err := f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), r1Lease.ReservationID)
	if err != nil || history.RetiredAt == nil || history.Settlement == nil {
		t.Fatalf("R1 not safely retired: %+v %v", history, err)
	}
	reject.Store(false)
	other := f.create("releases", map[string]any{"project_id": f.project, "name": "competing producer frontier", "status": "in_progress"})
	bID := f.create("tasks", map[string]any{"project_id": f.project, "release_id": other, "name": "producer occurrence B", "release_addition_approved_by": "fixture operator", "release_addition_reason": "seed task for active scheduler frontier"})
	if err := producer(other).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := acquires.Load()
	if err := producer(f.release).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if acquires.Load() != before || f.capacity() != 1 || f.count("SELECT count(*) FROM task_queue WHERE task_id=?", o) != 0 || f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending'", bID) != 1 {
		t.Fatalf("retired R1 bypassed B's quota: acquires=%d→%d capacity=%d", before, acquires.Load(), f.capacity())
	}
	b, lease, authority := f.clockedLease(t, nil)
	if lease.TaskID != bID {
		t.Fatalf("worker selected %s want B=%s", lease.TaskID, bID)
	}
	cancel, done := f.runOnce(t, b, lease, authority, nativeProducerEngine(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
		return gate.StageOutput{Data: "B complete"}, nil
	}), nil)
	result := nativeAwait(t, done)
	cancel()
	if result.err != nil {
		t.Fatal(result.err)
	}
	if err := producer(f.release).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	slots, err := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
	if err != nil || len(slots) != 1 {
		t.Fatalf("R2 missing: %+v %v", slots, err)
	}
	r2 := slots[0]
	if r2.Request.ReservationID == history.Request.ReservationID || r2.Key != history.Key || r2.OccurrenceID != history.OccurrenceID || r2.RunID == history.RunID || r2.RunID == "" || r2.RetiredAt != nil {
		t.Fatalf("R2 reused/rotated wrong identity: R1=%+v R2=%+v", history, r2)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var joined sync.WaitGroup
	joined.Add(2)
	go func() {
		defer joined.Done()
		<-start
		_, e := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).RetireSchedulerCapacity(t.Context(), history, *history.Settlement)
		results <- e
	}()
	go func() {
		defer joined.Done()
		<-start
		got, created, e := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).ReserveSchedulerCapacity(t.Context(), r2.Request, 1)
		if e == nil && (created || !reflect.DeepEqual(got, r2)) {
			e = fmt.Errorf("R2 writer changed accepted association: %+v", got)
		}
		results <- e
	}()
	close(start)
	joined.Wait()
	close(results)
	for e := range results {
		if e != nil {
			t.Error(e)
		}
	}
	after, err := f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), r2.Request.ReservationID)
	if err != nil || !reflect.DeepEqual(after, r2) || f.capacity() != 1 {
		t.Fatalf("late R1 settlement retired R2: %+v %v", after, err)
	}
	old, err := f.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), history.Request.ReservationID)
	if err != nil || !reflect.DeepEqual(old, history) {
		t.Fatalf("R1 reactivated/history changed: %+v %v", old, err)
	}
	if err := producer(f.release).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.capacity() != 1 || f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=? AND status='pending'", o, r2.RunID, r2.ProviderAdmissionKey) != 1 {
		t.Fatal("cold producer lost accepted R2 after writer race")
	}
}
