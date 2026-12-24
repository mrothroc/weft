package worker

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/executor"
)

type retentionProbe struct {
	executor.TaskSource
	executor.Provisioner
	*auditLoopStore
	t                               *testing.T
	h                               *LeaseHandle
	arm                             string
	delivery, deletion, disposition time.Time
	reports, deletes, cleanups      int
	records                         []string
}

func (p *retentionProbe) Complete(ctx context.Context, _ string, _ executor.RunResult) error {
	p.reports++
	p.delivery, _ = ctx.Deadline()
	if time.Until(p.delivery) != 5*time.Second {
		p.t.Fatal("wrong prepared deadline")
	}
	if p.arm == "unconfirmed" {
		<-ctx.Done()
		return ctx.Err()
	}
	time.Sleep(time.Second)
	return ctx.Err()
}

func (p *retentionProbe) checkBinding(ctx context.Context) {
	b, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !b.Equal(p.h.binding) || ctx.Value(deliveryCapabilityKey{}) != p.h.delivery || executor.TerminalOutcomeLatchFromContext(ctx) != p.h.outcome {
		p.t.Fatal("retention lost prepared acquisition")
	}
}

func (p *retentionProbe) DeleteCheckpoint(ctx context.Context, id string) error {
	p.checkBinding(ctx)
	s := p.h.outcome.Snapshot()
	if !s.Accepted || !s.Confirmed || s.ConfirmationTransitions != 1 || p.reports != 1 {
		p.t.Fatalf("delete before confirmation: %+v", s)
	}
	p.deletes++
	p.deletion, _ = ctx.Deadline()
	// Hold the physical delete across the original deadline, even on the broken path.
	release := p.delivery.Add(500 * time.Millisecond)
	time.Sleep(time.Until(release))
	if p.arm == "timeout" {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.expired() {
		return auditLossForBinding(p.h.binding, executor.LeaseLossExpired)
	}
	return p.auditLoopStore.DeleteCheckpoint(ctx, id)
}

func (p *retentionProbe) expired() bool {
	return (p.arm == "expiry" || p.arm == "refused-hold") && !time.Now().Before(p.delivery.Add(500*time.Millisecond))
}

func (p *retentionProbe) RecordWorkspaceDisposition(ctx context.Context, _ *executor.Workspace, value string) error {
	if p.arm != "unconfirmed" {
		p.checkBinding(ctx)
	}
	p.disposition, _ = ctx.Deadline()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Only this arm requires the live checkpoint grant for the local record too.
	if p.arm == "refused-hold" && p.expired() {
		return auditLossForBinding(p.h.binding, executor.LeaseLossExpired)
	}
	p.records = append(p.records, value)
	return nil
}
func (p *retentionProbe) Cleanup(_ context.Context, ws *executor.Workspace) error {
	p.cleanups++
	if len(p.records) != 1 || p.records[0] != executor.WorktreeCleanupReady {
		p.t.Fatal("cleanup without disposition")
	}
	return os.Remove(ws.RootDir)
}

func TestTerminalRetentionDeadline(t *testing.T) {
	for _, arm := range []string{"timeout", "clear", "expiry", "refused-hold", "unconfirmed"} {
		t.Run(arm, func(t *testing.T) { synctest.Test(t, func(t *testing.T) { testTerminalRetention(t, arm) }) })
	}
}

func testTerminalRetention(t *testing.T, arm string) {
	lease, h := auditCheckpointBinding(t)
	p := &retentionProbe{t: t, h: h, arm: arm, auditLoopStore: &auditLoopStore{rows: map[string]executor.GateCheckpoint{lease.TaskID: auditCheckpoint(t, lease)}}}
	d, err := bindRunReporting(RunOnceConfig{Reporter: p, Checkpoints: p}, h, p, 1, "observational")
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithRunEventSession(h.Context(), d.session)
	d.finalizer = (&RunOnceExecutor{}).newFinalizer(ctx, lease, h, d)
	ws := &executor.Workspace{RootDir: t.TempDir()}
	d.finalizer.SetWorkspace(ws)
	result := d.finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportComplete}})
	resolved := executor.ResolveRunOutcome(ctx, result)
	obs := buildRunObservation(lease, d, resolved)
	_, statErr := os.Stat(ws.RootDir)
	cleared := arm == "clear"
	if p.reports != 1 || (len(p.rows) == 0) != cleared || (cleared && p.cleanups != 1) || (!cleared && p.cleanups != 0) || (cleared && !os.IsNotExist(statErr)) || (!cleared && statErr != nil) {
		t.Fatalf("reports=%d rows=%d cleanups=%d stat=%v result=%v", p.reports, len(p.rows), p.cleanups, statErr, result)
	}
	if arm == "unconfirmed" {
		var terminal *executor.TerminalReportError
		if !errors.As(result, &terminal) || !errors.Is(result, context.DeadlineExceeded) || !time.Now().Equal(p.delivery) || obs.Terminal.Confirmed || h.outcome.Confirmed() || p.deletes != 0 {
			t.Fatalf("unconfirmed delivery: %v %+v", result, obs.Terminal)
		}
		return
	}
	if arm == "refused-hold" {
		var recovery *executor.GateEvaluationRecoveryError
		if !errors.As(resolved, &recovery) || !errors.Is(resolved, executor.ErrLeaseLost) || len(p.records) != 0 {
			t.Fatalf("refused hold: %v records=%v", resolved, p.records)
		}
	} else if result != nil || resolved != nil {
		t.Fatalf("confirmed Complete: %v (resolved %v)", result, resolved)
	}
	if !obs.Terminal.Confirmed || p.deletes != 1 || !p.deletion.Equal(p.delivery.Add(time.Second)) || !p.disposition.Equal(p.delivery.Add(26*time.Second)) {
		t.Fatalf("confirmed=%t deletes=%d deletion=%v disposition=%v", obs.Terminal.Confirmed, p.deletes, p.deletion, p.disposition)
	}
	kind, value := "recovery_hold", executor.WorktreeRecoveryUnsettled
	if cleared {
		kind, value = "workspace_disposition", executor.WorktreeCleanupReady
	}
	if len(obs.Events) != 3 || obs.Events[0].Event.Kind != "terminal_outcome" || obs.Events[1].Event.Kind != "checkpoint_clear" || obs.Events[1].Accepted != cleared || obs.Events[2].Event.Kind != kind || obs.Events[2].Accepted != (arm != "refused-hold") {
		t.Fatalf("receipts: %+v", obs.Events)
	}
	if arm != "refused-hold" && (len(p.records) != 1 || p.records[0] != value) {
		t.Fatalf("records=%v", p.records)
	}
	if cleared {
		return
	}
	cause := error(context.DeadlineExceeded)
	if p.expired() {
		cause = executor.ErrLeaseLost
		s := h.outcome.Snapshot()
		if time.Since(p.delivery.Add(500*time.Millisecond)) > 100*time.Millisecond || s.Diagnostics == 0 || s.Loss != nil || s.ConfirmationTransitions != 1 {
			t.Fatalf("expiry handling: %+v at %v", s, time.Now())
		}
	}
	var failure *executor.SinkDeliveryError
	if len(obs.Failures) == 0 || !errors.As(obs.Failures[0], &failure) || failure.Kind != "checkpoint_clear" || !errors.Is(failure, cause) {
		t.Fatalf("missing clearance failure: %v", obs.Failures)
	}
}

type retentionDeadlineSink struct{ deadline time.Time }

func (s *retentionDeadlineSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	s.deadline, _ = ctx.Deadline()
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "test"}, ctx.Err()
}

func TestTerminalRetentionDeadlineGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lease, h := auditCheckpointBinding(t)
		sink := &retentionDeadlineSink{}
		d, err := bindRunReporting(RunOnceConfig{Sink: sink}, h, nil, 1, "observational")
		if err != nil {
			t.Fatal(err)
		}
		ctx := executor.WithRunEventSession(h.Context(), d.session)
		f := (&RunOnceExecutor{}).newFinalizer(ctx, lease, h, d)
		request := executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportComplete}}
		prepared, err := f.Prepare(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		deadline, _ := prepared.Deadline()
		detached := context.WithoutCancel(prepared)
		check := func(kind string, budget time.Duration, want time.Time) {
			t.Helper()
			call := detached
			if budget > 0 {
				bounded, cancel := context.WithTimeout(call, budget)
				defer cancel()
				call = bounded
			}
			_, err := guardEventSink(sink, h).Deliver(call, executor.RunEvent{Kind: kind, Durability: "required"})
			if err != nil || !sink.deadline.Equal(want) {
				t.Errorf("%s confirmed=%v budget=%v: got %v want %v err=%v", kind, h.outcome.Confirmed(), budget, sink.deadline, want, err)
			}
		}
		check("checkpoint_clear", time.Minute, deadline)
		// The injected sink confirms through the finalizer without guardedSource.
		if err := f.Finalize(ctx, request); err != nil {
			t.Fatal(err)
		}
		check("checkpoint_clear", time.Minute, time.Now().Add(time.Minute))
		check("checkpoint_clear", time.Second, time.Now().Add(time.Second))
		check("checkpoint_clear", 0, deadline)
		check("terminal_outcome", time.Minute, deadline)
	})
}

func TestTerminalRetentionDeadlineLostHandle(t *testing.T) {
	_, h := auditCheckpointBinding(t)
	if !h.Lose(executor.LeaseLossExpired, nil) {
		t.Fatal("lease loss did not win")
	}
	detached, cancel := context.WithTimeout(context.WithoutCancel(h.Context()), time.Minute)
	defer cancel()
	bound, done := h.boundEventCall(detached, "recovery_hold")
	defer done()
	if !errors.Is(context.Cause(bound), executor.ErrLeaseLost) {
		t.Fatalf("missing immediate cancellation: %v", context.Cause(bound))
	}
	sink := &retentionDeadlineSink{}
	_, err := guardEventSink(sink, h).Deliver(detached, executor.RunEvent{Kind: "recovery_hold", Durability: "required"})
	if !errors.Is(err, executor.ErrLeaseLost) || !sink.deadline.IsZero() {
		t.Fatalf("lost handle reached sink: %v %v", sink.deadline, err)
	}
}
