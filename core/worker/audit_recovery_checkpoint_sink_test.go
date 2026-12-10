package worker

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type lingeringAuditDiagnostic struct {
	base                               executor.EventSink
	entered, canceled, release, exited chan struct{}
}

func (s *lingeringAuditDiagnostic) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	if e.Kind != "output_tail" {
		return s.base.Deliver(ctx, e)
	}
	close(s.entered)
	<-ctx.Done()
	close(s.canceled)
	<-s.release
	close(s.exited)
	return executor.EventReceipt{}, ctx.Err()
}
func auditCheckpointBinding(t *testing.T) (*executor.TaskLease, *LeaseHandle) {
	t.Helper()
	lease := &executor.TaskLease{TaskID: "item-a", ExecutionID: "execution-a", LeaseToken: "token-a", LeaseGeneration: "1", Run: fixtureRun("token-a", "1")}
	copy, h, err := captureRunExecution(t.Context(), lease, nil, nil, false, func(context.Context, executor.LeaseLoss) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Retire)
	return copy, h
}
func auditCheckpoint(t *testing.T, lease *executor.TaskLease) executor.GateCheckpoint {
	t.Helper()
	return executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, PassedGates: []gate.GateResult{{GateName: "initial_check", Passed: true}}})
}
func TestWorkerAuditRecoveryCheckpointAfterDiagnosticPreemption(t *testing.T) {
	for _, projection := range []bool{false, true} {
		name := "main_direct_checkpoint_control"
		if projection {
			name = "sink_checkpoint"
		}
		t.Run(name, func(t *testing.T) {
			lease, h := auditCheckpointBinding(t)
			store := &auditLoopStore{rows: make(map[string]executor.GateCheckpoint)}
			backend := &auditLoopBackend{kind: "loss", reason: executor.LeaseLossOwnerMismatch, store: store, refused: make(chan struct{})}
			physical := guardedCheckpoints{store, h}
			source := guardTaskSource(backend, h)
			sink := &lingeringAuditDiagnostic{base: executor.NewLegacyEventSink(h.binding, executor.LegacyEventPorts{Source: source, Checkpoints: physical}), entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{}), exited: make(chan struct{})}
			defer func() { close(sink.release); waitRenewalSignal(t, sink.exited, "diagnostic writer did not exit") }()
			session, err := executor.NewRunEventSession(h.binding, sink, 1)
			if err != nil {
				t.Fatal(err)
			}
			diagnosticDone := make(chan struct{})
			go func() {
				_, _ = session.Deliver(h.Context(), executor.RunEvent{Kind: "output_tail", Payload: json.RawMessage(`{"output":"pending"}`)})
				close(diagnosticDone)
			}()
			waitRenewalSignal(t, sink.entered, "diagnostic writer did not enter")
			projected := executor.NewSinkTaskSource(session, source)
			initial := executor.GateEvaluationRecord{TaskID: lease.TaskID, GateName: "initial_check", Outcome: executor.GateEvaluationOutcomePassed}
			if err := executor.PersistGateEvaluation(h.Context(), projected, initial, nil); err != nil {
				t.Fatal(err)
			}
			waitRenewalSignal(t, sink.canceled, "required audit did not preempt diagnostic")
			waitRenewalSignal(t, diagnosticDone, "diagnostic retained ordered slot")
			// The provider remains blocked after cancellation, deterministically keeping
			// diagnosticIO occupied. Main's guarded store has no diagnostic admission.
			var checkpoints executor.CheckpointStore = physical
			if projection {
				checkpoints = executor.NewSinkCheckpointStore(session, physical)
			}
			saved := executor.SaveWorkspaceCheckpointMetered(h.Context(), checkpoints, auditCheckpoint(t, lease), executor.NewWorkspaceRecoveryState(true))
			refusal := initial
			refusal.GateName = "remote_check"
			refusal.Outcome = executor.GateEvaluationOutcomeUnavailable
			if err := executor.PersistGateEvaluation(h.Context(), projected, refusal, nil); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("refusal lost captured outcome: %v", err)
			}
			backend.mu.Lock()
			handle, before := backend.handle, backend.before
			backend.mu.Unlock()
			if handle != h {
				t.Fatal("refusal did not observe synchronously captured handle")
			}
			if !saved || before == nil || len(before.PassedGates) != 1 {
				t.Fatalf("diagnostic starvation lost acknowledged checkpoint: saved=%v handle_captured=%v before=%v", saved, handle != nil, before)
			}
		})
	}
}

type auditOrderContext struct {
	context.Context
	queued chan struct{}
	once   sync.Once
}

func (c *auditOrderContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.queued) })
	return c.Context.Done()
}

type blockedAuditCheckpointStore struct {
	auditLoopStore
	entered, release chan struct{}
	canceled         bool
}

func (s *blockedAuditCheckpointStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	close(s.entered)
	<-s.release
	s.canceled = ctx.Err() != nil
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.auditLoopStore.SaveCheckpoint(ctx, cp)
}
func TestWorkerAuditRecoveryCheckpointSaveOrderedBeforeRequired(t *testing.T) {
	lease, h := auditCheckpointBinding(t)
	store := &blockedAuditCheckpointStore{auditLoopStore: auditLoopStore{rows: make(map[string]executor.GateCheckpoint)}, entered: make(chan struct{}), release: make(chan struct{})}
	physical := guardedCheckpoints{store, h}
	backend := &wfMockBackend{}
	session, err := executor.NewRunEventSession(h.binding, executor.NewLegacyEventSink(h.binding, executor.LegacyEventPorts{Source: backend, Checkpoints: physical}), 1)
	if err != nil {
		t.Fatal(err)
	}
	projected := executor.NewSinkCheckpointStore(session, physical)
	saved := make(chan bool, 1)
	go func() {
		saved <- executor.SaveWorkspaceCheckpointMetered(h.Context(), projected, auditCheckpoint(t, lease), executor.NewWorkspaceRecoveryState(true))
	}()
	waitRenewalSignal(t, store.entered, "checkpoint writer did not enter")
	requiredCtx := &auditOrderContext{Context: h.Context(), queued: make(chan struct{})}
	required := make(chan error, 1)
	go func() {
		_, err := session.Deliver(requiredCtx, executor.RunEvent{Kind: "progress", Payload: json.RawMessage(`{"percentage":10}`)})
		required <- err
	}()
	// Deliver calls Done only after reserving required-event priority; the
	// checkpoint is still physically blocked when that priority is requested.
	waitRenewalSignal(t, requiredCtx.queued, "required event did not request ordered slot")
	close(store.release)
	select {
	case ok := <-saved:
		if !ok {
			t.Fatal("required event canceled in-flight checkpoint save")
		}
	case <-time.After(time.Second):
		t.Fatal("checkpoint save did not finish")
	}
	select {
	case err := <-required:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("required event did not follow checkpoint")
	}
	if store.canceled {
		t.Fatal("diagnostic preemption canceled recovery checkpoint context")
	}
	_, receipts := session.Observation()
	if len(receipts) != 2 || !receipts[0].Accepted || !receipts[1].Accepted || receipts[0].Event.Kind != "checkpoint_save" || receipts[0].Sequence >= receipts[1].Sequence {
		t.Fatalf("checkpoint/required ordering lost: %+v", receipts)
	}
}

type refusedAuditCheckpointStore struct {
	executor.CheckpointStore
	cause error
}

func (s refusedAuditCheckpointStore) SaveCheckpoint(context.Context, executor.GateCheckpoint) error {
	return s.cause
}

type auditCheckpointDisposition struct {
	wfMockProvisioner
	values []string
}

func (p *auditCheckpointDisposition) RecordWorkspaceDisposition(_ context.Context, _ *executor.Workspace, value string) error {
	p.values = append(p.values, value)
	return nil
}
func TestWorkerAuditRecoveryCheckpointSaveFailurePending(t *testing.T) {
	lease, h := auditCheckpointBinding(t)
	cause := errors.New("checkpoint writer unavailable")
	store := refusedAuditCheckpointStore{CheckpointStore: &auditLoopStore{rows: make(map[string]executor.GateCheckpoint)}, cause: cause}
	session, err := executor.NewRunEventSession(h.binding, executor.NewLegacyEventSink(h.binding, executor.LegacyEventPorts{Checkpoints: guardedCheckpoints{store, h}}), 1)
	if err != nil {
		t.Fatal(err)
	}
	recovery := executor.NewWorkspaceRecoveryState(false)
	if executor.SaveWorkspaceCheckpointMetered(h.Context(), executor.NewSinkCheckpointStore(session, store), auditCheckpoint(t, lease), recovery) {
		t.Fatal("failed save acknowledged")
	}
	if session.CheckWorkflowEffects() != nil {
		t.Fatal("best-effort checkpoint error stopped ordinary workflow")
	}
	failures := session.Failures()
	var failure *executor.SinkDeliveryError
	if len(failures) != 1 || !errors.As(failures[0], &failure) || failure.Kind != "checkpoint_save" || failure.Durability != "best-effort" || !errors.Is(failure, cause) {
		t.Fatalf("checkpoint failure classification lost: %v", failures)
	}
	recovery.TerminalConfirmed()
	provider := &auditCheckpointDisposition{}
	allowed, err := recovery.PrepareCleanup(h.Context(), provider, &executor.Workspace{RootDir: t.TempDir()})
	if allowed || err != nil || len(provider.values) != 1 || provider.values[0] != executor.WorktreeRecoveryUnsettled {
		t.Fatalf("failed save lost recovery-pending retention: allowed=%v values=%v err=%v", allowed, provider.values, err)
	}
}
