package pluginserver

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
)

type schedulerUnknownTerminal struct {
	*schedulerExecutionBridge
	committed        bool
	unknown          atomic.Bool
	lateRenewals     atomic.Int64
	declines         atomic.Int64
	calls            atomic.Int64
	entered, release chan struct{}
}

func (b *schedulerUnknownTerminal) Complete(ctx context.Context, token string, r executor.RunResult) error {
	b.calls.Add(1)
	close(b.entered)
	select {
	case <-b.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if b.committed {
		if e := b.schedulerExecutionBridge.Complete(ctx, token, r); e != nil {
			return e
		}
	}
	b.unknown.Store(true)
	return errors.New("terminal acknowledgement unavailable")
}
func (b *schedulerUnknownTerminal) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	if b.unknown.Load() {
		b.lateRenewals.Add(1)
	}
	return b.schedulerExecutionBridge.RenewLease(ctx, ref)
}
func (b *schedulerUnknownTerminal) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	b.declines.Add(1)
	return b.schedulerExecutionBridge.DeclineLease(ctx, ref)
}

func TestSchedulerProducer_TerminalDeliveryUncertainty(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "unknown_no_commit"
		if committed {
			name = "commit_reply_lost"
		}
		t.Run(name, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "uncertain terminal routing")
			h := newSchedulerHostFixture(t, f)
			h.deps.BootConfig.ExecutionTimeout = 30 * time.Second
			if e := h.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			backend, lease := schedulerHostWorker(t, f)
			var providerKey string
			if e := f.store.DB().QueryRow("SELECT admission_key FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&providerKey); e != nil {
				t.Fatal(e)
			}
			bridge := &schedulerExecutionBridge{b: backend}
			reporter := &schedulerUnknownTerminal{schedulerExecutionBridge: bridge, committed: committed, entered: make(chan struct{}), release: make(chan struct{})}
			engine, _ := schedulerCLIEngine(t, bridge, "#!/bin/sh\ncat >/dev/null\nprintf 'completed engine output'\n")
			factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
			provisioner := renewalWorkspace{root: h.root}
			wf := worker.NewWorkflowRunner(reporter, factory, provisioner, nil)
			runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: reporter, EngineFactory: factory, Provisioner: provisioner, Workflow: wf, Locker: reporter, LockerID: "host-worker"})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			var once sync.Once
			release := func() { once.Do(func() { close(reporter.release) }) }
			type result struct {
				observation worker.RunObservation
				err         error
			}
			resultCh := make(chan result, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				o, e := runner.RunOnce(ctx, worker.RunInput{Lease: lease.ToTaskLease(), Authority: reporter, RenewalCadence: 100 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
				resultCh <- result{o, e}
			}()
			defer func() { release(); cancel(); <-finished }()
			select {
			case <-reporter.entered:
			case result := <-resultCh:
				t.Fatalf("worker returned before terminal boundary: %+v %v", result.observation, result.err)
			case <-ctx.Done():
				t.Fatal("worker terminal boundary not reached")
			}
			// Engine EOF and a queued terminal call are not a provider receipt.
			before := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if e := before.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 1 {
				t.Fatalf("engine EOF/blocked report settled capacity: %d %v", n, e)
			}
			release()
			resultValue := <-resultCh
			observation, e := resultValue.observation, resultValue.err
			var refusal *executor.TerminalReportError
			if !errors.As(e, &refusal) || !reporter.unknown.Load() || reporter.calls.Load() != 1 || observation.Terminal.Confirmed {
				t.Fatalf("unknown terminal lost disposition: %+v calls=%d err=%v", observation, reporter.calls.Load(), e)
			}
			if reporter.declines.Load() != 0 || reporter.lateRenewals.Load() != 0 {
				t.Fatalf("uncertain terminal released or prolonged source: declines=%d renewals=%d", reporter.declines.Load(), reporter.lateRenewals.Load())
			}
			bridge.mu.Lock()
			for _, step := range bridge.order {
				if step == "escalate" || len(step) > 5 && step[:5] == "fail:" {
					t.Errorf("unknown terminal emitted fallback report: %s", step)
				}
			}
			bridge.mu.Unlock()
			var status string
			if e = f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&status); e != nil {
				t.Fatal(e)
			}
			if !committed {
				if status != "leased" {
					t.Fatalf("unknown delivery changed queue disposition: %s", status)
				}
				// Workflow entry already moved the task into in_progress.
				// With no completion commit, that owned state persists.
				f.assertLifecycle(t, task, "in_progress", "host-worker")
				if _, e = f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), lease.Run.RunID); e != nil {
					t.Fatal(e)
				}
			}
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if e = cold.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			want := 1
			if committed {
				want = 0
			}
			if n, e := cold.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != want {
				t.Fatalf("uncertain terminal routing count=%d want=%d err=%v", n, want, e)
			}
			var count int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=?", task, lease.Run.RunID, providerKey).Scan(&count); e != nil || count != 1 {
				t.Fatalf("expiry/restart lost accepted identity: %d %v", count, e)
			}
		})
	}
}
