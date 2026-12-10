package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkerLoopTimeoutLogRetainsCauseWithoutSecrets(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "workflow"}[workflow], func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			if !workflow {
				f.lease.Workflow = nil
			}
			f.lease.Contract.ExecutionTimeout = time.Millisecond
			secret := "observation-log-secret-canary"
			original := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New(secret)}
			f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
				<-ctx.Done()
				return gate.StageOutput{}, original
			}
			logs := terminalLogs(t)
			loop := f.loop(false, nil)
			err := loop.runTask(t.Context(), f.lease)
			var observation *execproc.ProcessObservationError
			if !errors.Is(err, executor.ErrExecutionTimeout) || !errors.As(err, &observation) || observation != original {
				t.Fatalf("causes lost: %v", err)
			}
			text := logs.text()
			if !strings.Contains(text, "task execution timed out") || strings.Contains(text, secret) {
				t.Fatalf("unsafe/missing actual WorkerLoop log: %s", text)
			}
			f.trace.wantReports(t, "fail")
			f.evidence(t, true, true)
		})
	}
}

type drainGuardPort struct {
	executor.TaskSource
	drains   int
	evidence executor.DrainEvidence
}

func (p *drainGuardPort) FailWithDrain(ctx context.Context, token, reason string, d executor.DrainEvidence) error {
	p.evidence = *executor.CloneDrainEvidence(&d)
	p.drains++
	return p.Fail(ctx, token, reason)
}
func (p *drainGuardPort) EscalateWithDrain(ctx context.Context, token string, e executor.EscalationEvent, d executor.DrainEvidence) error {
	p.evidence = *executor.CloneDrainEvidence(&d)
	p.drains++
	return p.Escalate(ctx, token, e)
}
func TestProcessDrainPortPreservesPresenceAbsenceAndLegacyCapabilities(t *testing.T) {
	for bits := 0; bits < 8; bits++ {
		for _, present := range []bool{false, true} {
			base := &guardTestSource{t: t}
			source := guardCapabilitySource(base, bits)
			if present {
				source = executor.PreserveProcessDrainPort(source, &drainGuardPort{TaskSource: source})
			}
			h := newLeaseHandle(t.Context(), lossTestBinding(), nil, nil)
			guarded := guardTaskSource(source, h)
			_, has := guarded.(executor.ProcessDrainReporter)
			if has != present {
				t.Fatal("guard changed drain-port presence")
			}
			session, err := executor.NewRunEventSession(h.binding, executor.NewLegacyEventSink(h.binding, executor.LegacyEventPorts{Source: guarded}), 1)
			if err != nil {
				t.Fatal(err)
			}
			sink := executor.NewSinkTaskSource(session, guarded)
			_, has = sink.(executor.ProcessDrainReporter)
			if has != present {
				t.Fatal("sink changed drain-port presence")
			}
			for _, value := range []executor.TaskSource{guarded, sink} {
				_, got := value.(executor.OutputReporter)
				_, want := source.(executor.OutputReporter)
				if got != want {
					t.Fatal("output capability changed")
				}
				_, got = value.(executor.WorkflowStateReporter)
				_, want = source.(executor.WorkflowStateReporter)
				if got != want {
					t.Fatal("state capability changed")
				}
				_, got = value.(executor.GateEvaluationRecorder)
				_, want = source.(executor.GateEvaluationRecorder)
				if got != want {
					t.Fatal("audit capability changed")
				}
			}
			h.Retire()
		}
	}
}

type legacySettlementSource struct {
	executor.TaskSource
	settles  int
	binding  executor.LeaseBinding
	evidence executor.DrainEvidence
}

func (s *legacySettlementSource) ProcessDrainPolicy() executor.ProcessDrainPolicy {
	return executor.ProcessDrainPolicy{Provider: "legacy-provider"}
}
func (s *legacySettlementSource) ObserveProcessSettlement(_ context.Context, b executor.LeaseBinding, d executor.DrainEvidence) {
	s.settles++
	s.binding = b
	s.evidence = d
}
func TestProcessDrainLegacyPermitSettlementObservedExactlyOnce(t *testing.T) {
	source := &legacySettlementSource{TaskSource: &guardTestSource{t: t}}
	ctx := executor.CaptureProcessDrainContext(t.Context(), source)
	if err := executor.AttemptDrainFromContext(ctx).Register(ctx, "pending-launch"); err != nil {
		t.Fatal(err)
	}
	releases := 0
	h := newLeaseHandle(ctx, lossTestBinding(), func() { releases++ }, nil)
	if !h.Lose(executor.LeaseLossExpired, nil) {
		t.Fatal("loss did not win")
	}
	h.Retire()
	h.Retire()
	if releases != 1 || source.settles != 1 || !source.binding.Equal(lossTestBinding()) || source.evidence.State != "unknown" {
		t.Fatalf("wrong settlement: releases=%d events=%d", releases, source.settles)
	}
}

func TestProcessDrainLegacySettlementUsesFrozenReport(t *testing.T) {
	source := &legacySettlementSource{TaskSource: &guardTestSource{t: t}}
	ctx := executor.CaptureProcessDrainContext(t.Context(), source)
	scope := executor.AttemptDrainFromContext(ctx)
	if err := scope.Register(ctx, "launch"); err != nil {
		t.Fatal(err)
	}
	h := newLeaseHandle(ctx, lossTestBinding(), nil, nil)
	frozen := scope.Snapshot()
	_, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.binding, Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportFail, Reason: executor.ExecutionTimeoutReason, ProcessDrain: &frozen}}}, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := scope.Finished(ctx, execproc.ProcessEvidence{Nonce: "launch", NotStarted: true, DrainKnown: true}); err != nil {
		t.Fatal(err)
	}
	h.Retire()
	if source.settles != 1 || source.evidence.State != "unknown" {
		t.Fatal("late observation silently weakened frozen unknown settlement")
	}
}

func TestProcessDrainPortDeliveredThroughBothWorkerRunners(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "workflow"}[workflow], func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			if !workflow {
				f.lease.Workflow = nil
			}
			f.lease.Contract.ExecutionTimeout = time.Millisecond
			evidence := execproc.ProcessEvidence{Nonce: "launch", Joined: true, Owned: []execproc.ProcessIdentity{{PID: 77, Birth: "retained-child"}}}
			original := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Evidence: &evidence, Err: errors.New("private-observation-canary")}
			f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
				<-ctx.Done()
				return gate.StageOutput{}, original
			}
			port := &drainGuardPort{TaskSource: f.backend}
			source := executor.PreserveProcessDrainPort(f.backend, port)
			if err := f.loop(false, source).runTask(t.Context(), f.lease); !errors.Is(err, executor.ErrExecutionTimeout) {
				t.Fatalf("timeout classification changed: %v", err)
			}
			if port.drains != 1 || port.evidence.State != "unknown" || len(port.evidence.Evidence) != 1 || port.evidence.Evidence[0].Owned[0].PID != 77 {
				t.Fatal("sole report lost retained process evidence through worker wrappers")
			}
			f.trace.wantReports(t, "fail")
			f.evidence(t, true, true)
		})
	}
}

type capacityPolicySource struct {
	executor.TaskSource
	declared bool
}

func (s capacityPolicySource) ProcessDrainPolicy() executor.ProcessDrainPolicy {
	return executor.ProcessDrainPolicy{Provider: "test", HoldsUnknown: s.declared}
}
func TestProcessCapacityDeclaredUnknownPermit(t *testing.T) {
	for _, declared := range []bool{false, true} {
		for _, lose := range []bool{false, true} {
			t.Run(fmt.Sprintf("declared=%v/loss=%v", declared, lose), func(t *testing.T) {
				releases := 0
				ctx := executor.CaptureProcessDrainContext(t.Context(), capacityPolicySource{declared: declared})
				h := newLeaseHandle(ctx, lossTestBinding(), func() { releases++ }, nil)
				if lose {
					h.Lose(executor.LeaseLossExpired, nil)
				}
				h.Retire()
				want := 1
				if declared {
					want = 0
				}
				if releases != want {
					t.Fatalf("permit releases=%d want=%d", releases, want)
				}
			})
		}
	}
}

func TestProcessCapacityConfirmedProofAndComplete(t *testing.T) {
	for _, kind := range []executor.TerminalReportKind{executor.TerminalReportFail, executor.TerminalReportComplete} {
		for _, confirmed := range []bool{false, true} {
			for _, known := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/confirmed=%v/known=%v", kind, confirmed, known), func(t *testing.T) {
					ctx := executor.CaptureProcessDrainContext(t.Context(), capacityPolicySource{declared: true})
					releases := 0
					h := newLeaseHandle(ctx, lossTestBinding(), func() { releases++ }, nil)
					d := executor.DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}}
					if known {
						d.State = "proven_drained"
						d.Evidence = []execproc.ProcessEvidence{{Nonce: "not-started", NotStarted: true, DrainKnown: true}}
					}
					_, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.binding, Reports: []executor.TerminalPayload{{Kind: kind, Reason: executor.ExecutionTimeoutReason, ProcessDrain: &d}}}, time.Now().Add(time.Second))
					if err != nil {
						t.Fatal(err)
					}
					if confirmed {
						if err := h.ConfirmTerminal(); err != nil {
							t.Fatal(err)
						}
					}
					h.Retire()
					h.Retire()
					want := 0
					if confirmed && (known || kind == executor.TerminalReportComplete) {
						want = 1
					}
					if releases != want {
						t.Fatalf("releases=%d want=%d", releases, want)
					}
				})
			}
		}
	}
}

func TestProcessCapacityPositiveLossWaitsForAcknowledgement(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprint(known), func(t *testing.T) {
			d := executor.DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}}
			if known {
				d.State = "proven_drained"
				d.Evidence = []execproc.ProcessEvidence{{Nonce: "known", NotStarted: true, DrainKnown: true}}
			}
			ctx := executor.WithProcessDrainEvidence(executor.CaptureProcessDrainContext(t.Context(), capacityPolicySource{declared: true}), d)
			releases := 0
			h := newLeaseHandle(ctx, lossTestBinding(), func() { releases++ }, nil)
			h.Lose(executor.LeaseLossExpired, nil)
			h.Retire()
			if releases != 0 {
				t.Fatal("loss released before provider acknowledgement")
			}
			ack, ok := any(h).(interface{ confirmProcessLoss(executor.DrainEvidence) })
			if !ok {
				t.Fatal("declared loss acknowledgement has no permit owner")
			}
			ack.confirmProcessLoss(d)
			h.Retire()
			want := 0
			if known {
				want = 1
			}
			if releases != want {
				t.Fatalf("post-ack releases=%d want=%d", releases, want)
			}
		})
	}
}

type capacityLossAckSource struct {
	capacityPolicySource
	entered, allow chan struct{}
}

func (s *capacityLossAckSource) ReportLeaseLoss(ctx context.Context, _ executor.LeaseLoss) error {
	close(s.entered)
	select {
	case <-s.allow:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestProcessCapacityLossPublicationConfirmsOnlyOriginalProof(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprint(known), func(t *testing.T) {
			source := &capacityLossAckSource{capacityPolicySource: capacityPolicySource{declared: true}, entered: make(chan struct{}), allow: make(chan struct{})}
			d := executor.DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}}
			if known {
				d.State = "proven_drained"
				d.Evidence = []execproc.ProcessEvidence{{Nonce: "known", NotStarted: true, DrainKnown: true}}
			}
			ctx := executor.WithProcessDrainEvidence(executor.CaptureProcessDrainContext(t.Context(), source), d)
			binding := lossTestBinding()
			lease := executor.TaskLease{Run: binding.Run, ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, LeaseToken: binding.Lease.Token, LeaseGeneration: binding.Lease.Generation}
			released, acknowledged := make(chan struct{}), make(chan struct{})
			_, h, err := captureRunExecution(ctx, &lease, func() { close(released) }, nil, false, func(ctx context.Context, loss executor.LeaseLoss) {
				_ = publishRunLoss(ctx, source, func(_ executor.LeaseLoss, state string) {
					if state == "confirmed" {
						close(acknowledged)
					}
				}, loss, runLossPublication{})
			})
			if err != nil {
				t.Fatal(err)
			}
			h.Lose(executor.LeaseLossExpired, nil)
			select {
			case <-source.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("loss publication did not reach reporter")
			}
			h.Retire()
			select {
			case <-released:
				t.Fatal("released before provider acknowledgement")
			default:
			}
			close(source.allow)
			select {
			case <-acknowledged:
			case <-time.After(5 * time.Second):
				t.Fatal("loss acknowledgement did not return")
			}
			select {
			case <-released:
				if !known {
					t.Fatal("acknowledgement upgraded unknown proof")
				}
			default:
				if known {
					t.Fatal("acknowledged initial positive proof kept permit")
				}
			}
			h.Retire()
		})
	}
}
