package worker

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	wire "wefthq.dev/weft/core/plugin/transport"
)

func TestGateCredentialFollowsHeldLease(t *testing.T) {
	for _, state := range []string{"released", "settling", "finalized", "fenced", "deadline-equality", "past-deadline", "empty-token", "missing-binding", "conflicting-binding"} {
		t.Run(state, func(t *testing.T) {
			now := time.Now()
			binding := executor.LeaseBinding{TaskID: "task", Run: executor.RunBinding{Placement: "pool"}}
			h := newLeaseHandle(t.Context(), binding, nil, nil)
			t.Cleanup(h.Retire)
			h.taskToken = "fixture-gate-bearer"
			h.authorityDeadline = now.Add(time.Minute)
			h.authorityNow = func() time.Time { return now }
			ctx := executor.WithLeaseBinding(context.Background(), binding)
			if c, _, _, err := h.readGateCredential(ctx); err != nil || c == nil || c.Token() != h.taskToken || c.TaskID() != h.binding.TaskID {
				t.Fatal("live grant did not supply its bearer")
			}
			switch state {
			case "released":
				h.Retire()
			case "settling":
				if err := h.BeginSettling(); err != nil {
					t.Fatal(err)
				}
			case "finalized":
				if err := h.BeginSettling(); err != nil {
					t.Fatal(err)
				}
				if err := h.ConfirmTerminal(); err != nil {
					t.Fatal(err)
				}
			case "fenced":
				refusal := &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossOwnerMismatch}}
				if !h.loseRenewalRefusal(refusal, refusal) {
					t.Fatal("provider fence did not latch")
				}
			case "deadline-equality":
				now = h.authorityDeadline
			case "past-deadline":
				now = h.authorityDeadline.Add(time.Nanosecond)
			case "empty-token":
				h.taskToken = ""
			case "missing-binding":
				ctx = context.Background()
			case "conflicting-binding":
				binding.Run.Placement = "adhoc"
				ctx = executor.WithLeaseBinding(ctx, binding)
			}
			if c, _, _, _ := h.readGateCredential(ctx); c != nil {
				t.Fatal("closed grant supplied its bearer")
			}
		})
	}
}

func TestPoolCaptureRefusesConflictingPlacement(t *testing.T) {
	loop := newTestWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, 0, 0)
	run := fixtureRun("lease", "1")
	run.Placement = "adhoc"
	_, handle, err := loop.captureExecution(t.Context(), &executor.TaskLease{
		Run: run, LeaseToken: run.Lease.Token, LeaseGeneration: run.Lease.Generation,
	}, nil)
	if handle != nil {
		loop.retireExecution(handle)
	}
	var refused *RunAdmissionError
	if !errors.As(err, &refused) || handle != nil {
		t.Fatalf("worker accepted a provider placement conflicting with its pool path: %v", err)
	}
}

type poolGateReaderProbe struct {
	t     *testing.T
	token string
	calls int
}

func (p *poolGateReaderProbe) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	p.t.Error("pool gate reached the plain runner")
	return nil, errors.New("missing reader")
}

func (p *poolGateReaderProbe) RunGatesWithCredential(ctx context.Context, names []string, output gate.StageOutput, reader wire.GateCredentialReader) (*gate.RunResult, error) {
	p.calls++
	if !wire.GateCredentialRequired(ctx) || reader == nil {
		p.t.Fatal("guarded pool gate lacked its marker or reader")
	}
	if credential, _, _, err := reader(ctx); err != nil || (p.token == "" && credential != nil) ||
		(p.token != "" && (credential == nil || credential.Token() != p.token)) {
		p.t.Fatalf("pool gate reader returned unexpected authority: %v", err)
	}
	return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{GateName: names[0], Passed: true}}}, nil
}

func TestResumedPoolGateKeepsReaderWithoutToken(t *testing.T) {
	store := newResumeMockCheckpointStore()
	store.add(validCheckpoint(t))
	gates := &poolGateReaderProbe{t: t}
	loop := newWorkerLoopForResume(&resumeMockBackend{}, gates, store)
	if err := loop.resumePendingCheckpoints(t.Context()); err != nil {
		t.Fatal(err)
	}
	if gates.calls != 1 {
		t.Fatalf("resumed run did not evaluate its pending gate through the pool reader: calls=%d", gates.calls)
	}
}
