package worker

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type legacyDeliveryBackend struct {
	*deliveryBackend
	ackRefused    bool
	firstDeadline time.Time
}

func (b *legacyDeliveryBackend) AckTask(context.Context, string) error {
	if b.ackRefused {
		return errors.New("ack failed")
	}
	return nil
}
func (b *legacyDeliveryBackend) Fail(ctx context.Context, _ string, _ string) error {
	b.reports.Add(1)
	b.firstDeadline, _ = ctx.Deadline()
	return b.held(ctx)
}
func (b *legacyDeliveryBackend) Escalate(ctx context.Context, _ string, _ executor.EscalationEvent) error {
	b.reports.Add(1)
	b.firstDeadline, _ = ctx.Deadline()
	return b.held(ctx)
}
func TestWorkerLegacyTerminalSequenceSurvivesShutdown(t *testing.T) {
	for _, path := range []string{"ack", "provision", "engine", "budget"} {
		t.Run(path, func(t *testing.T) {
			w, b := deliveryLoop(t, false, false)
			source := &legacyDeliveryBackend{deliveryBackend: b, ackRefused: path == "ack"}
			w.reporter = source
			switch path {
			case "provision":
				w.provisioner = &wfMockProvisioner{provisionErr: errors.New("provision failed")}
			case "engine":
				w.engineFactory = func(string) (executor.RuntimeEngine, error) {
					return workerRuntimeEngineFunc(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
						return gate.StageOutput{}, errors.New("engine failed")
					}), nil
				}
			case "budget":
				b.lease.Contract.RevisionBudget = 0
				w.gateRunner = &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
					return rejectResult("inspect", "rejected"), nil
				}}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer b.unblock()
			done := make(chan error, 1)
			go func() { done <- w.Run(ctx) }()
			reportCtx := deliveryEntry(t, b)
			cancel()
			select {
			case <-reportCtx.Done():
				t.Error("legacy determined Fail inherited local shutdown")
			case <-time.After(100 * time.Millisecond):
			}
			b.unblock()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("legacy determined sequence was undelivered: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("legacy sequence did not drain")
			}
			if b.reports.Load() != 1 {
				t.Errorf("legacy prepared sequence report count=%d want one", b.reports.Load())
			}
		})
	}
}
