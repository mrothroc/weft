package worker

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkerResumeDeterminedReportSurvivesShutdown(t *testing.T) {
	for _, path := range []string{"all-passed", "remaining", "missing", "rejected"} {
		t.Run(path, func(t *testing.T) {
			w, b := deliveryLoop(t, false, false)
			b.lease = nil
			store := newResumeMockCheckpointStore()
			cp := terminalCheckpoint("resume-delivery-task", "resume-row", t.TempDir())
			if path == "all-passed" {
				cp.PassedGates = []gate.GateResult{{GateName: "inspect", Passed: true}}
			}
			if path == "missing" {
				cp.WorkspacePath += "/absent"
			}
			if path == "rejected" {
				cp.RequiredEngine, cp.Model = "stub", "resume-model"
				w.gateRunner = &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
					return &gate.RunResult{Accepted: false}, nil
				}}
			}
			store.add(cp)
			w.SetCheckpointStore(store)
			w.leaser.(*fixtureRenewalLeaser).resolver = store
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer b.unblock()
			done := make(chan error, 1)
			go func() { done <- w.Run(ctx) }()
			reportCtx := deliveryEntry(t, b)
			if path == "rejected" {
				d, ok := reportCtx.Value(deliveryCapabilityKey{}).(*preparedDelivery)
				if !ok {
					t.Error("resumed rejection lacked terminal preparation")
				} else {
					payload := d.outcome.Reports[0]
					if payload.Kind != executor.TerminalReportEscalate || payload.Event.Reason != "GATE_REJECTED_ON_RESUME" || payload.Event.Metadata["engine"] != cp.RequiredEngine || payload.Event.Metadata["model"] != cp.Model {
						t.Errorf("resumed rejection prepared wrong payload: %+v", payload)
					}
					if err := w.runs.undeliveredError(); err == nil || !strings.Contains(err.Error(), cp.TaskID) {
						t.Errorf("resumed rejection missing from delivery ledger: %v", err)
					}
				}
			}
			cancel()
			select {
			case <-reportCtx.Done():
				t.Error("resumed determined report inherited local shutdown")
			case <-time.After(100 * time.Millisecond):
			}
			if path == "rejected" {
				select {
				case err := <-done:
					t.Errorf("resumed rejection returned before acknowledgment: %v", err)
				default:
				}
				select {
				case <-b.closed:
					t.Error("resumed rejection closed lifecycle before acknowledgment")
				default:
				}
				if store.count() != 1 {
					t.Error("resumed rejection removed checkpoint before acknowledgment")
				}
			}
			b.unblock()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("resumed report undelivered: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Error("resumed report did not drain")
			}
			if path == "rejected" {
				select {
				case <-b.closed:
				default:
					t.Error("resumed rejection did not close lifecycle after drain")
				}
				if b.complete.Load() != 0 {
					t.Error("resumed rejection submitted Complete")
				}
			}
			if b.reports.Load() != 1 || store.count() != 0 {
				t.Error("resumed report was not accepted before checkpoint removal")
			}
		})
	}
}
func TestWorkerStartupPruneRefusalRetainsCheckpoint(t *testing.T) {
	store := newResumeMockCheckpointStore()
	cp := terminalCheckpoint("prune-refusal", "prune-row", t.TempDir())
	cp.ExpiresAt = time.Now().Add(-time.Second)
	store.add(cp)
	cause := errors.New("refused")
	backend := &reportBackend{report: func(string, string) error { return cause }}
	w := newTestWorkerLoop(nil, backend, nil, nil, nil, nil, WorkerIdentity{}, 1, 0, 0)
	w.SetCheckpointStore(store)
	w.leaser.(*fixtureRenewalLeaser).resolver = store
	err := w.processCheckpoint(context.Background(), &cp)
	if !errors.Is(err, cause) || store.count() != 1 {
		t.Errorf("refused prune escalation = %v, rows=%d; want the refusal and the row retained", err, store.count())
	}
}

type pruneBindingBackend struct {
	*deliveryBackend
	captured atomic.Bool
}

func (b *pruneBindingBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	if _, ok := executor.LeaseBindingFromContext(ctx); ok {
		b.captured.Store(true)
	}
	return b.deliveryBackend.Escalate(ctx, token, event)
}

// A checkpoint without a complete saved acquisition is never pruned under an
// invented authority: it is retained, nothing is reported, and startup stops.
func TestWorkerStartupPruneDoesNotInventAuthority(t *testing.T) {
	for _, arm := range []string{"expired", "missing-fields", "empty-gates", "no-token", "no-task"} {
		t.Run(arm, func(t *testing.T) {
			w, b := deliveryLoop(t, false, false)
			source := &pruneBindingBackend{deliveryBackend: b}
			w.reporter = source
			store := newResumeMockCheckpointStore()
			cp := terminalCheckpoint("prune-authority", "prune-row", t.TempDir())
			cp.ExecutionID = ""
			cp.LeaseGeneration = ""
			switch arm {
			case "expired":
				cp.ExpiresAt = time.Now().Add(-time.Second)
			case "missing-fields":
				cp.WorkspacePath = ""
			case "empty-gates":
				cp.GateNames = nil
			case "no-token":
				cp.LeaseToken = ""
			case "no-task":
				cp.TaskID = ""
			}
			store.add(cp)
			w.SetCheckpointStore(store)
			w.leaser.(*fixtureRenewalLeaser).resolver = store
			var losses atomic.Int32
			w.SetLeaseLossObserver(func(executor.LeaseLoss, string) { losses.Add(1) })
			b.unblock()
			err := w.processCheckpoint(context.Background(), &cp)
			var admission *RunAdmissionError
			if !errors.As(err, &admission) {
				t.Errorf("unbound checkpoint = %v, want run admission refusal", err)
			}
			if len(w.snapshotHandles()) != 0 || len(w.sem) != 0 || losses.Load() != 0 || source.captured.Load() {
				t.Error("startup prune fabricated acquisition authority")
			}
			if b.reports.Load() != 0 || store.count() != 1 {
				t.Errorf("unbound checkpoint reported %d times, rows=%d", b.reports.Load(), store.count())
			}
			if cp.TaskID == "" && w.runs.undeliveredError() != nil {
				t.Error("startup prune invented undelivered task identity")
			}
		})
	}
}

type multiDeliveryLeaser struct {
	*deliveryBackend
	leases []*executor.TaskLease
	next   atomic.Int32
}

func (b *multiDeliveryLeaser) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	n := int(b.next.Add(1)) - 1
	if n < len(b.leases) {
		return b.leases[n], nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestWorkerShutdownMultipleUndeliveredTasks(t *testing.T) {
	w, b := deliveryLoop(t, false, true)
	a, z := *b.lease, *b.lease
	a.TaskID = "alpha-task"
	a.ExecutionID = "alpha-run"
	z.TaskID = "zeta-task"
	z.ExecutionID = "zeta-run"
	b.entered = make(chan context.Context, 2)
	leaser := &multiDeliveryLeaser{deliveryBackend: b, leases: []*executor.TaskLease{&z, &a}}
	w = newTestWorkerLoop(leaser, b, b, w.engineFactory, w.provisioner, w.gateRunner, WorkerIdentity{}, 2, time.Millisecond, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	deliveryEntry(t, b)
	deliveryEntry(t, b)
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "alpha-task, zeta-task") {
			t.Errorf("Run omitted or reordered undelivered tasks: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Error("multiple undelivered tasks exceeded shared drain")
	}
	select {
	case <-b.closed:
		t.Error("transport closed before actual background drain")
	default:
	}
	b.unblock()
	select {
	case <-b.closed:
	case <-time.After(2 * time.Second):
		t.Error("transport retained after actual background drain")
	}
}

func TestWorkerStartupUndeliveredReportReturnsError(t *testing.T) {
	w, b := deliveryLoop(t, false, false)
	b.lease = nil
	store := newResumeMockCheckpointStore()
	cp := terminalCheckpoint("prune-timeout-task", "prune-timeout-row", t.TempDir())
	cp.ExpiresAt = time.Now().Add(-time.Second)
	store.add(cp)
	w.SetCheckpointStore(store)
	w.leaser.(*fixtureRenewalLeaser).resolver = store
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	reportCtx := deliveryEntry(t, b)
	select {
	case <-reportCtx.Done():
	case <-time.After(6 * time.Second):
		t.Fatal("startup report lacked original budget")
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	cutoff := time.After(time.Second)
	for b.polled.Load() == 0 {
		select {
		case <-tick.C:
		case <-cutoff:
			t.Fatal("startup did not finish after report cutoff")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), cp.TaskID) {
			t.Errorf("startup cutoff forgot retired undelivered report: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("startup cutoff did not drain")
	}
}

type notificationRefusalBackend struct {
	*deliveryBackend
	stop                     context.CancelFunc
	delivery                 *preparedDelivery
	phaseDeadline            time.Time
	progressBound, failBound time.Duration
	sameDelivery             bool
}

func (b *notificationRefusalBackend) Progress(ctx context.Context, _ string, _ int, message string) error {
	if strings.Contains(message, `"workflow_state":"checked"`) {
		b.delivery, _ = ctx.Value(deliveryCapabilityKey{}).(*preparedDelivery)
		deadline, _ := ctx.Deadline()
		if b.delivery != nil && !deadline.After(b.delivery.deadline) {
			b.phaseDeadline = b.delivery.deadline
			b.progressBound = time.Until(deadline)
		}
		b.stop()
		return errors.New("final progress refused")
	}
	return nil
}
func (b *notificationRefusalBackend) Fail(ctx context.Context, token, reason string) error {
	deadline, _ := ctx.Deadline()
	b.sameDelivery = b.delivery != nil && ctx.Value(deliveryCapabilityKey{}) == b.delivery && b.delivery.deadline.Equal(b.phaseDeadline) && !deadline.After(b.phaseDeadline)
	b.failBound = time.Until(deadline)
	return b.deliveryBackend.Fail(ctx, token, reason)
}
func TestTerminalDeliveryFinalProgressRefusalReportsOnce(t *testing.T) {
	w, b := deliveryLoop(t, true, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	reporter := &notificationRefusalBackend{deliveryBackend: b, stop: cancel}
	w.reporter = reporter
	if err := w.Run(ctx); err != nil {
		t.Errorf("final progress fallback Run error: %v", err)
	}
	if b.reports.Load() != 1 || b.complete.Load() != 0 {
		t.Errorf("final progress refusal must report exactly one Fail: reports=%d complete=%d", b.reports.Load(), b.complete.Load())
	}
	if !reporter.sameDelivery || reporter.progressBound <= 0 || reporter.progressBound > executor.TerminalDrainBudget || reporter.failBound <= 0 || reporter.failBound > executor.TerminalDrainBudget {
		t.Errorf("fallback changed delivery or exceeded budget: progress=%s fail=%s", reporter.progressBound, reporter.failBound)
	}
}

func TestWorkflowInitialHandlerStillTraversesBeforeReadiness(t *testing.T) {
	w, b := deliveryLoop(t, true, false)
	b.lease.Workflow.StartState = "checked"
	b.lease.Workflow.TargetState = "finished"
	b.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, escalation_handler: pause}\n - {name: finished, terminal: true, terminal_kind: success}", 1)
	b.lease.Workflow.ProcessYAML = strings.Replace(b.lease.Workflow.ProcessYAML, "- {from: working, to: [checked]}", "- {from: working, to: [checked]}\n - {from: checked, to: [finished]}", 1)
	b.lease.Workflow.ProcessYAML = strings.SplitN(b.lease.Workflow.ProcessYAML, "gate_bindings:", 2)[0]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case <-b.entered:
	case <-time.After(time.Second):
		t.Error("initial handler incorrectly determined outcome before traversal")
	}
	b.unblock()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("initial handler fixture did not drain")
	}
	if b.complete.Load() != 1 {
		t.Error("initial handler changed existing completion path")
	}
}

type sequentialPruneBackend struct {
	*deliveryBackend
	first, second               chan struct{}
	releaseFirst, releaseSecond chan struct{}
	calls                       atomic.Int32
}

func (b *sequentialPruneBackend) Escalate(ctx context.Context, _ string, _ executor.EscalationEvent) error {
	n := b.calls.Add(1)
	var release chan struct{}
	if n == 1 {
		close(b.first)
		release = b.releaseFirst
	} else {
		close(b.second)
		release = b.releaseSecond
	}
	select {
	case <-release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestWorkerStartupCheckpointsRemainSequentialBeforePolling(t *testing.T) {
	w, b := deliveryLoop(t, false, false)
	b.lease = nil
	source := &sequentialPruneBackend{deliveryBackend: b, first: make(chan struct{}), second: make(chan struct{}), releaseFirst: make(chan struct{}), releaseSecond: make(chan struct{})}
	w.reporter = source
	store := newResumeMockCheckpointStore()
	store.add(executor.GateCheckpoint{TaskID: "startup-one", LeaseToken: "startup-row-one", LeaseGeneration: "1", ExecutionID: "startup-run-one", ExpiresAt: time.Now().Add(-time.Second)})
	store.add(executor.GateCheckpoint{TaskID: "startup-two", LeaseToken: "startup-row-two", LeaseGeneration: "1", ExecutionID: "startup-run-two", ExpiresAt: time.Now().Add(-time.Second)})
	w.SetCheckpointStore(store)
	w.leaser.(*fixtureRenewalLeaser).resolver = store
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	<-source.first
	select {
	case <-source.second:
		t.Error("startup checkpoints overlapped before first acknowledgment")
	case <-time.After(100 * time.Millisecond):
	}
	if b.polled.Load() != 0 {
		t.Error("worker polled before startup checkpoint completion")
	}
	close(source.releaseFirst)
	select {
	case <-source.second:
	case <-time.After(time.Second):
		t.Fatal("second startup checkpoint not reached")
	}
	if b.polled.Load() != 0 {
		t.Error("worker polled before startup checkpoint completion")
	}
	close(source.releaseSecond)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	cutoff := time.After(time.Second)
	for b.polled.Load() == 0 {
		select {
		case <-tick.C:
		case <-cutoff:
			t.Fatal("polling did not follow startup completion")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if source.calls.Load() != 2 || store.count() != 0 {
		t.Error("startup did not settle each checkpoint once")
	}
}

func TestWorkerResumeRejectionLeaseLossRetainsCheckpoint(t *testing.T) {
	store := newResumeMockCheckpointStore()
	cp := terminalCheckpoint("lost-resume", "lost-row", t.TempDir())
	store.add(cp)
	backend := &reportBackend{report: func(string, string) error {
		t.Error("lost resumed rejection submitted a terminal report")
		return nil
	}}
	gates := &wfMockGateRunner{fn: func(ctx context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
		h := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
		h.Lose(executor.LeaseLossExpired, errors.New("lease expired during gate"))
		return &gate.RunResult{Accepted: false}, nil
	}}
	w := newTestWorkerLoop(nil, backend, nil, nil, nil, gates, WorkerIdentity{}, 1, 0, 0)
	w.SetCheckpointStore(store)
	w.leaser.(*fixtureRenewalLeaser).resolver = store
	if err := w.processCheckpoint(context.Background(), &cp); !errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("resumed rejection lost lease classification: %v", err)
	}
	assertKept(t, store, cp.TaskID)
	if store.deleteCount != 0 {
		t.Error("lost resumed rejection deleted checkpoint")
	}
}
