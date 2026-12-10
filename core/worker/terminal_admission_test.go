package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func preparedTestHandle(t *testing.T, reports []executor.TerminalPayload, configure ...func(*executor.PreparedOutcome)) (*LeaseHandle, executor.TerminalDelivery, context.CancelFunc) {
	t.Helper()
	parent, cancel := context.WithCancel(context.Background())
	h := newLeaseHandle(parent, executor.LeaseBinding{TaskID: "permit-task", ExecutionID: "permit-run", Lease: executor.LeaseRef{Token: "permit-row", Generation: "1"}}, nil, nil)
	t.Cleanup(func() { cancel(); h.Retire() })
	outcome := executor.PreparedOutcome{Binding: h.Binding(), Reports: reports, Entry: &executor.TerminalEntry{From: "working", State: "done"}, Progress: &executor.TerminalProgress{Percentage: 90, Message: "done"}}
	for _, option := range configure {
		option(&outcome)
	}
	d, err := h.Prepare(h.Context(), outcome, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return h, d, cancel
}
func TestTerminalDeliveryRejectsForeignCapability(t *testing.T) {
	for _, arm := range []string{"missing", "binding-task", "binding-execution", "binding-generation", "binding-token", "token", "payload", "edge", "progress", "repeated-entry", "repeated-progress"} {
		t.Run(arm, func(t *testing.T) {
			h, d, _ := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportComplete, Result: executor.RunResult{Success: true}}})
			var calls atomic.Int32
			s := guardTaskSource(&capabilitySource{calls: &calls}, h)
			ctx := d.Context()
			token := h.Binding().Lease.Token
			var err error
			switch arm {
			case "missing":
				ctx = context.Background()
				err = s.Complete(ctx, token, executor.RunResult{Success: true})
			case "binding-task", "binding-execution", "binding-generation", "binding-token":
				binding := h.Binding()
				switch arm {
				case "binding-task":
					binding.TaskID = "foreign"
				case "binding-execution":
					binding.ExecutionID = "foreign"
				case "binding-generation":
					binding.Lease.Generation = "foreign"
				case "binding-token":
					binding.Lease.Token = "foreign"
				}
				ctx = executor.WithLeaseBinding(ctx, binding)
				err = s.Complete(ctx, token, executor.RunResult{Success: true})
			case "token":
				err = s.Complete(ctx, "foreign", executor.RunResult{Success: true})
			case "payload":
				err = s.Complete(ctx, token, executor.RunResult{Success: false})
			case "edge":
				err = s.(executor.WorkflowStateReporter).EnterWorkflowState(ctx, token, "foreign", "done")
			case "progress":
				err = s.Progress(ctx, token, 91, "done")
			case "repeated-entry":
				state := s.(executor.WorkflowStateReporter)
				if e := state.EnterWorkflowState(ctx, token, "working", "done"); e != nil {
					t.Fatal(e)
				}
				calls.Store(0)
				err = state.EnterWorkflowState(ctx, token, "working", "done")
			case "repeated-progress":
				if e := s.Progress(ctx, token, 90, "done"); e != nil {
					t.Fatal(e)
				}
				calls.Store(0)
				err = s.Progress(ctx, token, 90, "done")
			}
			if err == nil || calls.Load() != 0 {
				t.Errorf("foreign delivery capability reached provider: arm=%s err=%v calls=%d", arm, err, calls.Load())
			}
		})
	}
}

type capabilitySource struct {
	executor.TaskSource
	calls *atomic.Int32
}

func (s *capabilitySource) Complete(context.Context, string, executor.RunResult) error {
	s.calls.Add(1)
	return nil
}
func (s *capabilitySource) Fail(context.Context, string, string) error { s.calls.Add(1); return nil }
func (s *capabilitySource) Escalate(context.Context, string, executor.EscalationEvent) error {
	s.calls.Add(1)
	return nil
}
func (s *capabilitySource) Progress(context.Context, string, int, string) error {
	s.calls.Add(1)
	return nil
}
func (s *capabilitySource) EnterWorkflowState(context.Context, string, string, string) error {
	s.calls.Add(1)
	return nil
}

func TestTerminalDeliveryNoExtraEffects(t *testing.T) {
	h, _, cancel := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportComplete, Result: executor.RunResult{Success: true}}})
	cancel()
	var calls atomic.Int32
	if err := h.ordinary(context.WithoutCancel(h.Context()), func(context.Context) error { calls.Add(1); return nil }); err == nil {
		t.Error("prepared window admitted ordinary effects")
	}
	if h.Active() || h.Check() == nil || calls.Load() != 0 {
		t.Error("prepared window reopened engine gate retry or provisioning authority")
	}
}
func TestTerminalDeliveryReadinessCancellationOrdering(t *testing.T) {
	t.Run("cancel-first", func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		h := newLeaseHandle(parent, executor.LeaseBinding{TaskID: "ordered", ExecutionID: "ordered-run"}, nil, nil)
		cancel()
		defer h.Retire()
		_, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(time.Second))
		if err == nil {
			t.Error("cancel-first resurrected terminal readiness")
		}
	})
	t.Run("ready-first", func(t *testing.T) {
		h, d, cancel := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportComplete, Result: executor.RunResult{Success: true}}})
		cancel()
		var calls atomic.Int32
		if err := guardTaskSource(&capabilitySource{calls: &calls}, h).Complete(d.Context(), h.Binding().Lease.Token, executor.RunResult{Success: true}); err != nil || calls.Load() != 1 {
			t.Errorf("ready-first lost terminal delivery: %v", err)
		}
	})
}
func TestTerminalDeliveryRejectsReportContinuation(t *testing.T) {
	t.Run("pair_readiness", func(t *testing.T) {
		h := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
		defer h.Retire()
		_, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportFail}, {Kind: executor.TerminalReportEscalate}}}, time.Now().Add(time.Second))
		if err == nil || h.delivery != nil || !h.Active() {
			t.Fatal("report continuation acquired readiness")
		}
	})
	for _, arm := range []string{"shutdown", "refusal", "loss", "expiry", "third"} {
		t.Run(arm, func(t *testing.T) {
			event := executor.EscalationEvent{TaskID: "permit-task", Reason: "review"}
			h, d, cancel := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportFail, Reason: "failed"}})
			var calls atomic.Int32
			s := guardTaskSource(&capabilitySource{calls: &calls}, h)
			deadline, _ := d.Context().Deadline()
			if err := s.Fail(d.Context(), h.Binding().Lease.Token, "failed"); err != nil {
				t.Fatal(err)
			}
			if !h.outcome.Confirmed() || !h.delivery.confirmed || h.delivery.index != 1 {
				t.Error("single Fail did not confirm")
			}
			switch arm {
			case "shutdown":
				cancel()
			case "loss":
				h.Lose(executor.LeaseLossCancelled, errors.New("provider cancelled"))
			case "expiry":
				h.loseRenewal(executor.LeaseLossExpired, errors.New("expired"))
			case "refusal":
				d.Publish(errors.New("refused"))
			}
			if err := s.Escalate(d.Bind(d.Context()), h.Binding().Lease.Token, event); err == nil || calls.Load() != 1 {
				t.Errorf("report continuation admitted: err=%v calls=%d", err, calls.Load())
			}
			if got, _ := d.Context().Deadline(); !got.Equal(deadline) {
				t.Error("successor refreshed deadline")
			}
			if h.delivery.index < 1 {
				t.Error("successor erased accepted Fail receipt")
			}
			if err := s.Escalate(d.Context(), h.Binding().Lease.Token, event); err == nil || calls.Load() != 1 {
				t.Errorf("third report admitted: %v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestTerminalDeliveryBudgetIsSingleAndBounded(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := newLeaseHandle(parent, executor.LeaseBinding{TaskID: "deadline", ExecutionID: "deadline-run"}, nil, nil)
	defer h.Retire()
	original := time.Now().Add(80 * time.Millisecond)
	d, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, original)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	<-d.Context().Done()
	var calls atomic.Int32
	if err := guardTaskSource(&capabilitySource{calls: &calls}, h).Complete(d.Context(), h.Binding().Lease.Token, executor.RunResult{}); err == nil || calls.Load() != 0 {
		t.Error("expired original budget allowed terminal submission")
	}
	if _, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(time.Second)); err == nil {
		t.Error("delivery admitted a second window")
	}
}

func TestTerminalDeliveryIndependentCallDeadlineWins(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "call-deadline", ExecutionID: "call-run"}, nil, nil)
	defer h.Retire()
	ctx, cancel := context.WithTimeout(h.Context(), 50*time.Millisecond)
	defer cancel()
	expected, _ := ctx.Deadline()
	d, err := h.Prepare(ctx, executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	actual, _ := d.Context().Deadline()
	if actual != expected {
		t.Error("delivery detached independent reporting-call deadline")
	}
}

func TestTerminalDeliveryExpiryRevokesImmediately(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	released := make(chan struct{})
	observed := make(chan executor.LeaseLoss, 1)
	h := newLeaseHandle(parent, executor.LeaseBinding{TaskID: "expiry", ExecutionID: "expiry-run", Lease: executor.LeaseRef{Token: "expiry-row", Generation: "1"}}, func() { close(released) }, func(loss executor.LeaseLoss) { observed <- loss })
	defer h.Retire()
	var ticks atomic.Int64
	ticks.Store(time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		now := time.Unix(0, ticks.Load())
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}, nil
	}), time.Second)
	h.renewal = c
	defer c.stop()
	c.now = func() time.Time { return time.Unix(0, ticks.Load()) }
	var expire func()
	c.schedule = func(_ time.Duration, f func()) renewalTimer { expire = f; return renewalManualTimer{} }
	if err := c.admit(time.Second, false); err != nil {
		t.Fatal(err)
	}
	d, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ticks.Store(c.deadline.UnixNano())
	expire()
	select {
	case <-d.Context().Done():
	case <-time.After(time.Second):
		t.Error("confirmed expiry waited for delivery window")
	}
	select {
	case <-released:
	default:
		t.Error("confirmed expiry withheld permit")
	}
	select {
	case loss := <-observed:
		if loss.Reason != executor.LeaseLossExpired {
			t.Error("expiry lost reason")
		}
	default:
		t.Error("confirmed expiry did not publish loss")
	}
	var calls atomic.Int32
	if err := guardTaskSource(&capabilitySource{calls: &calls}, h).Complete(d.Context(), h.binding.Lease.Token, executor.RunResult{}); err == nil || calls.Load() != 0 {
		t.Error("confirmed expiry allowed completion")
	}
}

func TestTerminalJoinIndependentCancellationWins(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "join-cancel", ExecutionID: "join-cancel-run", Lease: executor.LeaseRef{Token: "join-row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	entered, release := make(chan struct{}), make(chan struct{})
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	}), 20*time.Second)
	h.renewal = c
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	defer c.stop()
	renewed := make(chan error, 1)
	go func() { renewed <- c.renew(false, false) }()
	<-entered
	localDone := make(chan struct{})
	defer close(localDone)
	h.mu.Lock()
	h.attemptDone = localDone
	h.mu.Unlock()
	started := make(chan struct{}, 1)
	h.joinStarted = started
	ctx, cancel := context.WithCancel(h.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := h.Prepare(ctx, executor.PreparedOutcome{Binding: h.binding, Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(500*time.Millisecond))
		done <- err
	}()
	waitRenewalSignal(t, started, "terminal reservation absent")
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("independent join cancellation was misclassified: %v", err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Error("independent cancellation waited for renewal join")
		<-done
	}
	close(release)
	<-renewed
}

func TestTerminalJoinCompletionAtDeadlineDoesNotSubmit(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "wake-deadline", ExecutionID: "wake-run"}, nil, nil)
	defer h.Retire()
	h.joinDeadlineSignal = make(chan time.Time)
	done := make(chan struct{})
	close(done)
	if err := h.joinTerminal(done, time.Now().Add(-time.Millisecond)); err == nil {
		t.Error("completed renewal bypassed post-wake reporting deadline")
	}
}
func TestTerminalJoinIsPerAcquisition(t *testing.T) {
	h, _, _ := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}})
	done := make(chan struct{})
	started := make(chan struct{}, 1)
	h.joinStarted = started
	waiting := make(chan error, 1)
	go func() { waiting <- h.joinTerminal(done, time.Now().Add(time.Second)) }()
	<-started
	sibling := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "sibling", ExecutionID: "sibling-run"}, nil, nil)
	defer sibling.Retire()
	finished := make(chan error, 1)
	go func() { finished <- sibling.BeginSettling() }()
	select {
	case err := <-finished:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Error("terminal join blocked independent acquisition")
	}
	close(done)
	<-waiting
}

func TestTerminalJoinDoesNotHoldHandleMutex(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "mutex-task", ExecutionID: "mutex-run", Lease: executor.LeaseRef{Token: "mutex-row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	entered, release := make(chan struct{}), make(chan struct{})
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	}), 20*time.Second)
	h.renewal = c
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	defer c.stop()
	renewed := make(chan error, 1)
	go func() { renewed <- c.renew(false, false) }()
	<-entered
	started := make(chan struct{}, 1)
	h.joinStarted = started
	joined := make(chan error, 1)
	go func() { joined <- h.BeginSettling() }()
	<-started
	lost := make(chan struct{})
	go func() { h.Lose(executor.LeaseLossHeartbeatRefused, errors.New("refused")); _ = h.Check(); close(lost) }()
	select {
	case <-lost:
	case <-time.After(100 * time.Millisecond):
		t.Error("terminal join held handle mutex across loss and safe read")
	}
	close(release)
	<-renewed
	<-joined
	<-lost
}

func TestWorkflowTerminalPreparationPreservesOptionalMethods(t *testing.T) {
	for bits := 0; bits < 8; bits++ {
		base := &guardTestSource{t: t}
		runner := &WorkflowRunner{}
		runner.reporter = guardCapabilitySource(base, bits)
		source := runner.reporter
		_, output := source.(executor.OutputReporter)
		_, state := source.(executor.WorkflowStateReporter)
		_, audit := source.(executor.GateEvaluationRecorder)
		if output != (bits&1 != 0) || state != (bits&2 != 0) || audit != (bits&4 != 0) {
			t.Errorf("workflow terminal facade changed optional support: mask=%d", bits)
		}
	}
}
func TestTerminalPreparationRejectsForeignIdentity(t *testing.T) {
	for _, arm := range []string{"task", "execution", "generation", "token"} {
		t.Run(arm, func(t *testing.T) {
			h := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
			defer h.Retire()
			foreign := h.Binding()
			switch arm {
			case "task":
				foreign.TaskID = "other"
			case "execution":
				foreign.ExecutionID = "other"
			case "generation":
				foreign.Lease.Generation = "other"
			case "token":
				foreign.Lease.Token = "other"
			}
			if _, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: foreign, Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(time.Second)); err == nil {
				t.Error("foreign outcome identity acquired delivery authority")
			}
		})
	}
}

type acceptedLossSource struct {
	*capabilitySource
	handle *LeaseHandle
}

func (s *acceptedLossSource) Complete(context.Context, string, executor.RunResult) error {
	s.calls.Add(1)
	s.handle.Lose(executor.LeaseLossOwnerMismatch, errors.New("later loss"))
	return nil
}
func TestTerminalDeliveryAcceptedReportPrecedesLateLoss(t *testing.T) {
	h, d, _ := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}})
	var calls atomic.Int32
	source := guardTaskSource(&acceptedLossSource{&capabilitySource{calls: &calls}, h}, h)
	if err := source.Complete(d.Context(), h.Binding().Lease.Token, executor.RunResult{}); err != nil || calls.Load() != 1 || !h.delivery.confirmed {
		t.Errorf("accepted acknowledgment was replaced by late loss: %v", err)
	}
}

type preparedEffectProvider struct {
	executor.Provisioner
	executor.CheckpointStore
	executor.Dehydrator
	calls *atomic.Int32
}

func (p preparedEffectProvider) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	p.calls.Add(1)
	return &executor.Workspace{}, nil
}
func (p preparedEffectProvider) SaveCheckpoint(context.Context, executor.GateCheckpoint) error {
	p.calls.Add(1)
	return nil
}
func (p preparedEffectProvider) Dehydrate(context.Context, *executor.Workspace, executor.DehydrationContext) (*executor.DehydrationPayload, error) {
	p.calls.Add(1)
	return &executor.DehydrationPayload{}, nil
}
func TestTerminalDeliveryAllowsOnlyPreparedEffects(t *testing.T) {
	for _, arm := range []string{"ack", "output", "audit", "factory", "engine", "gate", "retry", "provision", "dehydrate", "checkpoint"} {
		t.Run(arm, func(t *testing.T) {
			h := newLeaseHandle(context.Background(), lossTestBinding(), nil, nil)
			defer h.Retire()
			base := &guardTestSource{t: t}
			source := guardTaskSource(guardCapabilitySource(base, 7), h)
			var calls atomic.Int32
			provider := preparedEffectProvider{calls: &calls}
			var operation func(context.Context) error
			switch arm {
			case "ack":
				operation = func(ctx context.Context) error { return source.AckTask(ctx, h.Binding().Lease.Token) }
			case "output":
				operation = func(ctx context.Context) error {
					return source.(executor.OutputReporter).ReportOutput(ctx, h.Binding().Lease.Token, "ordinary")
				}
			case "audit":
				operation = func(ctx context.Context) error {
					return source.(executor.GateEvaluationRecorder).RecordGateEvaluation(ctx, executor.GateEvaluationRecord{TaskID: h.Binding().TaskID})
				}
			case "factory":
				w := &WorkerLoop{reporter: base, engineFactory: func(string) (executor.RuntimeEngine, error) { calls.Add(1); return guardTestEngine{calls: &calls}, nil }}
				scoped := w.executionLoop(h)
				operation = func(context.Context) error { _, err := scoped.engineFactory("engine"); return err }
			case "engine", "retry":
				engine := guardEngine(guardTestEngine{calls: &calls}, h)
				operation = func(ctx context.Context) error { _, err := engine.Execute(ctx, executor.TaskLease{}, nil); return err }
			case "gate":
				runner := guardedGates{guardTestGates{calls: &calls}, h}
				operation = func(ctx context.Context) error { _, err := runner.RunGates(ctx, nil, gate.StageOutput{}); return err }
			case "provision":
				p := guardedProvisioner{provider: provider, handle: h}
				operation = func(ctx context.Context) error { _, err := p.Provision(ctx, executor.ProvisionOpts{}); return err }
			case "dehydrate":
				p := guardedDehydrator{provider, h}
				operation = func(ctx context.Context) error {
					_, err := p.Dehydrate(ctx, nil, executor.DehydrationContext{})
					return err
				}
			case "checkpoint":
				p := guardedCheckpoints{provider, h}
				operation = func(ctx context.Context) error {
					return p.SaveCheckpoint(ctx, executor.GateCheckpoint{TaskID: h.Binding().TaskID, LeaseToken: h.Binding().Lease.Token, ExecutionID: h.Binding().ExecutionID})
				}
			}
			if err := operation(h.Context()); err != nil {
				t.Fatalf("ordinary effect positive control failed: %v", err)
			}
			if calls.Load()+base.calls.Load() != 1 {
				t.Fatal("ordinary effect positive control did not reach provider")
			}
			calls.Store(0)
			base.calls.Store(0)
			d, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}, Entry: &executor.TerminalEntry{From: "work", State: "done"}, Progress: &executor.TerminalProgress{Percentage: 90, Message: "done"}}, time.Now().Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if err := operation(d.Context()); err == nil || calls.Load()+base.calls.Load() != 0 {
				t.Errorf("prepared delivery admitted ordinary effect: %s", arm)
			}
			if err := source.(executor.WorkflowStateReporter).EnterWorkflowState(d.Context(), h.Binding().Lease.Token, "work", "done"); err != nil {
				t.Error(err)
			}
			if err := source.Progress(d.Context(), h.Binding().Lease.Token, 90, "done"); err != nil {
				t.Error(err)
			}
			if err := source.Complete(d.Context(), h.Binding().Lease.Token, executor.RunResult{}); err != nil {
				t.Error(err)
			}
		})
	}
}

type pruneDeleteBarrier struct {
	executor.CheckpointStore
	entered, release chan struct{}
}

func (s pruneDeleteBarrier) DeleteCheckpoint(context.Context, string) error {
	close(s.entered)
	<-s.release
	return nil
}

type pruneImmediateRefusal struct{ executor.TaskSource }

func (pruneImmediateRefusal) Escalate(context.Context, string, executor.EscalationEvent) error {
	return errors.New("prune report refused")
}

// A prune deletes only after its escalation is accepted; the delete that
// follows is administrative and never an undelivered report.
func TestStartupPruneDeletionDrainIsNotUndeliveredReport(t *testing.T) {
	w, _ := deliveryLoop(t, false, false)
	w.reporter = &resumeMockBackend{}
	entered, release := make(chan struct{}), make(chan struct{})
	w.SetCheckpointStore(pruneDeleteBarrier{entered: entered, release: release})
	cp := &executor.GateCheckpoint{TaskID: "prune-delete-task", LeaseToken: "prune-delete-row", LeaseGeneration: "1", ExecutionID: "prune-delete-run", ExpiresAt: time.Now().Add(-time.Second)}
	w.leaser.(*fixtureRenewalLeaser).savedRun = fixtureRun(cp.LeaseToken, cp.LeaseGeneration)
	done := make(chan error, 1)
	go func() { done <- w.processCheckpoint(context.Background(), cp) }()
	<-entered
	if err := w.runs.undeliveredError(); err != nil {
		t.Errorf("administrative prune deletion counted as undelivered report: %v", err)
	}
	close(release)
	<-done
}
func TestStartupPruneMissingIdentityHasNoUndeliveredName(t *testing.T) {
	for _, arm := range []string{"no-token", "no-task"} {
		t.Run(arm, func(t *testing.T) {
			w, _ := deliveryLoop(t, false, false)
			w.reporter = pruneImmediateRefusal{}
			cp := &executor.GateCheckpoint{TaskID: "prune-identity-task", LeaseToken: "prune-identity-row", ExpiresAt: time.Now().Add(-time.Second)}
			if arm == "no-token" {
				cp.LeaseToken = ""
			} else {
				cp.TaskID = ""
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_ = w.processCheckpoint(ctx, cp)
			if err := w.runs.undeliveredError(); err != nil {
				t.Errorf("startup prune invented missing report identity: %v", err)
			}
		})
	}
}
func TestTerminalPreparedOutcomeOwnsMutablePayload(t *testing.T) {
	event := executor.EscalationEvent{Metadata: map[string]string{"key": "original"}, Options: []string{"original"}, TaskSpec: []byte(`{"a":1}`)}
	h, d, _ := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportEscalate, Event: event}})
	event.Metadata["key"] = "changed"
	event.Options[0] = "changed"
	event.TaskSpec[5] = '2'
	payload := h.delivery.outcome.Reports[0]
	if payload.Event.Metadata["key"] != "original" || payload.Event.Options[0] != "original" || string(payload.Event.TaskSpec) != `{"a":1}` {
		t.Error("prepared outcome borrowed mutable event data")
	}
	var calls atomic.Int32
	if err := guardTaskSource(&capabilitySource{calls: &calls}, h).Escalate(d.Context(), h.Binding().Lease.Token, payload.Event); err != nil || calls.Load() != 1 {
		t.Errorf("frozen mutable outcome could not be delivered: %v", err)
	}
}
