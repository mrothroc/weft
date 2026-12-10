package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/queuecontract"
)

func sourceAcquisitionContext(ctx context.Context) context.Context {
	return queuecontract.WithAcquisition(ctx, queuecontract.WorkLease{AcquisitionID: "A", Generation: "1", ProviderNamespace: "provider", RepoRoot: "/project", LeaseToken: "actual-queue-token", Item: queuecontract.WorkItem{Key: "task"}})
}
func TestSchedulerFencing_GatedCompositeComplete(t *testing.T) {
	for _, loss := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "fenced"}[loss], func(t *testing.T) {
			updater := &mockTaskUpdater{}
			if loss {
				updater.completeErr = &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: "A", TaskID: "task", Lease: executor.LeaseRef{Token: "actual-queue-token", Generation: "1"}, Reason: executor.LeaseLossOwnerMismatch}}
			}
			claimer := &mockClaimer{}
			source := NewLocalTaskSource(claimer, updater, &mockEscalationCreator{})
			e := source.Complete(sourceAcquisitionContext(t.Context()), "task", executor.RunResult{Success: true})
			if (e != nil) != loss || loss && !errors.Is(e, executor.ErrLeaseLost) || len(updater.completeCalls) != 1 || len(updater.failCalls) != 0 || claimer.releasedID != "" {
				t.Fatal("composite completion used fallback/release or lost its disposition", e)
			}
		})
	}
}

type sourceProgressUpdater struct {
	mockTaskUpdater
	ack func()
}

func (u *sourceProgressUpdater) LogProgress(ctx context.Context, task string, n int, notes string) error {
	e := u.mockTaskUpdater.LogProgress(ctx, task, n, notes)
	if u.ack != nil {
		u.ack()
	}
	return e
}
func TestSchedulerFencing_GatedProgressLocalLoss(t *testing.T) {
	for _, scenario := range []string{"valid", "lost_before", "lost_after_ack"} {
		t.Run(scenario, func(t *testing.T) {
			owner, _, _ := newLeaseTestOwner(t, time.Minute)
			updater := &sourceProgressUpdater{}
			source := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})
			observed := 0
			source.SetProgressObserver(func(context.Context, string, int, string) { observed++ })
			if scenario == "lost_before" {
				owner.Retire()
			}
			if scenario == "lost_after_ack" {
				updater.ack = owner.Retire
			}
			e := source.Progress(sourceAcquisitionContext(owner.Context()), "task", 42, "buffered")
			if scenario == "lost_before" {
				if !errors.Is(e, executor.ErrLeaseLost) || len(updater.logProgressCalls) != 0 || observed != 0 {
					t.Fatal("lost gated holder reached progress consumer", e)
				}
			} else if e != nil || len(updater.logProgressCalls) != 1 || observed != map[bool]int{true: 1, false: 0}[scenario == "valid"] {
				t.Fatal("gated progress did not condition tracker observation on acknowledged live authority", e, observed)
			}
		})
	}
}
