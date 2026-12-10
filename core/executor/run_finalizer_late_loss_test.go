package executor

import (
	"context"
	"testing"
)

// The outcome owner keeps the first loss rejected after terminal confirmation,
// and none after retirement, so SettleLoss can report the loss as superseded
// without the worker re-deciding the outcome.
func TestTerminalOutcomeLatchRetainsFirstLateLossUntilRetired(t *testing.T) {
	binding := LeaseBinding{TaskID: "owner", Lease: LeaseRef{Token: "token", Generation: "generation"}}
	confirmedLatch := func(t *testing.T) *TerminalOutcomeLatch {
		owner := NewTerminalOutcomeLatch(binding)
		if err := owner.BeginReport(TerminalReportComplete, TerminalReportFacts{Active: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Acknowledge(TerminalReportFacts{Settling: true}); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	lost := func(reason LeaseLossReason) *LeaseLostError {
		return &LeaseLostError{Loss: LeaseLoss{TaskID: "owner", Reason: reason}}
	}

	owner := NewTerminalOutcomeLatch(binding)
	if owner.selectedLoss() != nil {
		t.Fatal("unlost latch selected a loss")
	}

	owner = confirmedLatch(t)
	if owner.ObserveLoss(lost(LeaseLossHeartbeatRefused), false) || owner.ObserveLoss(lost(LeaseLossExpired), true) {
		t.Fatal("loss won over a confirmed terminal")
	}
	if got := owner.selectedLoss(); got == nil || got.Reason != LeaseLossHeartbeatRefused {
		t.Fatalf("late loss = %+v, want the first rejected candidate", got)
	}
	if owner.LossError() != nil || !owner.CanCleanup() {
		t.Fatal("retained late loss changed the confirmed outcome")
	}

	owner = confirmedLatch(t)
	owner.Retire()
	if owner.ObserveLoss(lost(LeaseLossHeartbeatRefused), false) || owner.selectedLoss() != nil {
		t.Fatal("retired latch retained a loss")
	}

	owner = NewTerminalOutcomeLatch(binding)
	if !owner.ObserveLoss(lost(LeaseLossExpired), true) {
		t.Fatal("preconfirmation loss rejected")
	}
	if got := owner.selectedLoss(); got == nil || got.Reason != LeaseLossExpired {
		t.Fatalf("winning loss = %+v", got)
	}
}

func TestRunFinalizerSettleLossWithoutLossSettlesNothing(t *testing.T) {
	f := &RunFinalizer{owner: NewTerminalOutcomeLatch(LeaseBinding{TaskID: "owner"})}
	if got := f.SettleLoss(context.Background(), nil); got.Loss != nil || got.Superseded || got.Receipt.Attempted {
		t.Fatalf("settlement without loss = %+v", got)
	}
}
