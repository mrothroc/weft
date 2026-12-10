//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	weftlocal "wefthq.dev/weft/plugins/weft-local"

	"wefthq.dev/weft/core/gate"
)

type schedulerLifecycleGate struct {
	entered chan struct{}
	release chan struct{}
}

func (g schedulerLifecycleGate) RunGates(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	close(g.entered)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-g.release:
	}
	return &gate.RunResult{Accepted: true, GateFamilyName: names[0], Results: []gate.GateResult{{GateName: names[0], Passed: true}}}, nil
}

type schedulerLifecycleScope struct {
	daemon.ScopeProvider
	once  sync.Once
	ready chan struct{}
}

func (s *schedulerLifecycleScope) Recompute(ctx context.Context) error {
	e := s.ScopeProvider.Recompute(ctx)
	if e == nil {
		s.once.Do(func() { close(s.ready) })
	}
	return e
}

func TestSchedulerProducer_AcceptedWorkerSurvivesShutdown(t *testing.T) {
	for _, phase := range []string{"gate", "terminal_rpc"} {
		t.Run(phase, func(t *testing.T) {
			f, b, lease := schedulerParityLease(t)
			h := newSchedulerHostFixture(t, f)
			// schedulerParityLease uses the isolated direct-Service journal at root/daemon.db.
			h.deps.AdmissionJournal = admissionstore.New(filepath.Join(h.root, "daemon.db"))
			scope := &schedulerLifecycleScope{ScopeProvider: weftlocal.NewSDLCScopeProvider(f.store), ready: make(chan struct{})}
			producer, e := daemon.NewProducer(daemon.Config{MaxConcurrent: 1, DispatchInterval: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: h.backend(t), Scope: scope})
			if e != nil {
				t.Fatal(e)
			}
			engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'independently owned worker output'\n")
			gateBarrier := schedulerLifecycleGate{entered: make(chan struct{}), release: make(chan struct{})}
			terminalEntered, terminalRelease := make(chan struct{}), make(chan struct{})
			releaseTerminal := sync.OnceFunc(func() { close(terminalRelease) })
			defer releaseTerminal()
			if phase == "terminal_rpc" {
				close(gateBarrier.release)
				b.wire = func(ctx context.Context, fn func(context.Context, json.RawMessage) (json.RawMessage, error), raw json.RawMessage) (json.RawMessage, error) {
					if reflect.ValueOf(fn).Pointer() == reflect.ValueOf(b.b.handleComplete).Pointer() {
						close(terminalEntered)
						select {
						case <-terminalRelease:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					return fn(ctx, raw)
				}
			}
			workerCtx, stopWorker := context.WithTimeout(t.Context(), 20*time.Second)
			defer stopWorker()
			runner := schedulerExecutionRunner(t, b, engine, gateBarrier, h.root)
			workerDone := make(chan error, 1)
			workerJoined := make(chan struct{})
			t.Cleanup(func() { stopWorker(); <-workerJoined })
			go func() {
				defer close(workerJoined)
				_, e := schedulerRunLease(workerCtx, runner, b, lease)
				workerDone <- e
			}()
			select {
			case <-gateBarrier.entered:
			case e := <-workerDone:
				t.Fatalf("worker before gate: %v", e)
			case <-workerCtx.Done():
				t.Fatal("worker never reached gate")
			}
			if phase == "terminal_rpc" {
				select {
				case <-terminalEntered:
				case e := <-workerDone:
					t.Fatalf("worker before admitted terminal RPC: %v", e)
				case <-workerCtx.Done():
					t.Fatal("terminal RPC barrier missing")
				}
			}
			parent, stopProducer := context.WithCancel(t.Context())
			defer stopProducer()
			producerDone := make(chan error, 1)
			go func() { producerDone <- producer.Run(parent) }()
			select {
			case <-scope.ready:
			case e := <-producerDone:
				t.Fatalf("producer before ready: %v", e)
			case <-workerCtx.Done():
				stopProducer()
				t.Fatal("producer readiness missing")
			}
			stopProducer()
			select {
			case e := <-producerDone:
				if e != nil {
					t.Fatalf("producer shutdown: %v", e)
				}
			case <-workerCtx.Done():
				t.Fatal("producer waited for independently running worker")
			}
			var active int
			if e := f.store.DB().QueryRow("SELECT count(*) FROM work_sessions WHERE task_id=? AND repo_root=? AND status='active'", lease.TaskID, h.root).Scan(&active); e != nil || active != 1 {
				t.Fatalf("shutdown lost selected live session: count=%d err=%v", active, e)
			}
			if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 1 {
				t.Fatalf("shutdown retired live accepted work: %d %v", n, e)
			}
			if phase == "gate" {
				close(gateBarrier.release)
			} else {
				releaseTerminal()
			}
			if e := <-workerDone; e != nil {
				t.Fatalf("producer shutdown cancelled worker: %v", e)
			}
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			cold.deps.AdmissionJournal = admissionstore.New(filepath.Join(h.root, "daemon.db"))
			if e := cold.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			if n, e := cold.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 0 {
				t.Fatalf("cold completion capacity=%d %v", n, e)
			}
			if e := f.store.DB().QueryRow("SELECT count(*) FROM work_sessions WHERE task_id=? AND status='active'", lease.TaskID).Scan(&active); e != nil || active != 0 {
				t.Fatalf("terminal retained session: count=%d err=%v", active, e)
			}
			if len(record.quests) != 1 {
				t.Fatalf("worker attempts=%d", len(record.quests))
			}
			var feedback int
			if e := f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&feedback); e != nil || feedback != 1 {
				t.Fatalf("feedback=%d %v", feedback, e)
			}
			f.assertLifecycle(t, lease.TaskID, "completed", "")
		})
	}

}
