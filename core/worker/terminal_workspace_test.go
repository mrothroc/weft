package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

// TestTerminalAdmissionJoinsWorkspaceRenewalObserver was replaced by
// TestTerminalAdmissionJoinsAuthorityNotPhysicalRecorder and
// TestWorkspaceRenewalPositiveDispositionWaitsForRecorder.

func TestTerminalDeliveryWorkspaceObserverFailureIsEvidence(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "workspace-task", ExecutionID: "workspace-run", Lease: executor.LeaseRef{Token: "workspace-row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	o := newLeaseRenewalObserver()
	closeSink, err := o.subscribe(h.binding.Lease, func(LeaseRenewal) error { return errors.New("evidence unavailable") })
	if err != nil {
		t.Fatal(err)
	}
	defer closeSink()
	now := time.Now()
	base := &observationRenewer{reply: LeaseRenewal{Lease: h.binding.Lease, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
	c := newRenewalController(h, observedLeaseRenewer{TaskLeaser: base, renewer: base, observer: o}, time.Second)
	defer c.stop()
	h.renewal = c
	if err := c.admit(time.Minute, false); err != nil || h.LossError() != nil {
		t.Errorf("workspace evidence failure became lease loss: %v", err)
	}
	waitRenewalRecordStatus(t, o, h.binding.Lease, 0, true)
	o.mu.Lock()
	stale := o.stale[h.binding.Lease]
	o.mu.Unlock()
	if !stale {
		t.Error("workspace evidence failure was not marked stale")
	}
}
func TestTerminalDeliveryWorkspaceObserverClosePrecedesTeardown(t *testing.T) {
	o := newLeaseRenewalObserver()
	ref := executor.LeaseRef{Token: "observer-row", Generation: "1"}
	entered, release := make(chan struct{}), make(chan struct{})
	var writes atomic.Int32
	unsubscribe, err := o.subscribe(ref, func(LeaseRenewal) error {
		if writes.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	reply := LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}
	recorded := make(chan error, 1)
	go func() { recorded <- o.record(reply) }()
	<-entered
	closed := make(chan struct{})
	go func() { unsubscribe(); close(closed) }()
	select {
	case <-closed:
		t.Error("workspace observer close overtook admitted write")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-recorded
	<-closed
	if err := o.record(reply); err != nil || writes.Load() != 1 {
		t.Error("workspace renewal wrote after observer close")
	}
}
func TestTerminalJoinPromptObserverSafeReadReentry(t *testing.T) {
	var h *LeaseHandle
	observed := make(chan struct{})
	h = newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "reentry", ExecutionID: "reentry-run"}, nil, func(executor.LeaseLoss) { _ = h.LossError(); _ = h.Check(); close(observed) })
	defer h.Retire()
	done := make(chan struct{})
	go func() { h.Lose(executor.LeaseLossHeartbeatRefused, errors.New("refused")); close(done) }()
	select {
	case <-observed:
	case <-time.After(time.Second):
		t.Error("prompt observer safe read reentry blocked")
	}
	<-done
}

func TestTerminalDeliveryDoesNotExtendRenewalAuthority(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "authority", ExecutionID: "authority-run", Lease: executor.LeaseRef{Token: "authority-row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	entered, release := make(chan struct{}), make(chan struct{})
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	}), time.Second)
	h.renewal = c
	defer c.stop()
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	deadline, epoch := c.deadline, c.epoch
	renewed := make(chan error, 1)
	go func() { renewed <- c.renew(false, false) }()
	<-entered
	settled := make(chan error, 1)
	go func() { settled <- h.BeginSettling() }()
	cutoff := time.After(time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for h.Active() {
		select {
		case <-tick.C:
		case <-cutoff:
			t.Fatal("settling not published")
		}
	}
	close(release)
	<-renewed
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deadline != deadline || c.epoch != epoch {
		t.Error("settling extended confirmed renewal authority")
	}
}

func TestTerminalRenewalRefusalPreventsSubmission(t *testing.T) {
	released := make(chan struct{})
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "refused-task", ExecutionID: "refused-run", Lease: executor.LeaseRef{Token: "refused-row", Generation: "1"}}, func() { close(released) }, nil)
	defer h.Retire()
	entered, release := make(chan struct{}), make(chan struct{})
	c := newRenewalController(h, renewalFunc(func(context.Context, executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{TaskID: h.binding.TaskID, ExecutionID: h.binding.ExecutionID, Lease: h.binding.Lease, Reason: executor.LeaseLossCancelled}}
	}), time.Second)
	h.renewal = c
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	defer c.stop()
	renewed := make(chan error, 1)
	go func() { renewed <- c.renew(false, false) }()
	<-entered
	source := newSettlementControlSource(h)
	defer source.unblock()
	terminal := make(chan error, 1)
	go func() {
		terminal <- guardTaskSource(source, h).Complete(h.Context(), h.binding.Lease.Token, executor.RunResult{})
	}()
	waitRenewalSignal(t, source.entered, "terminal mutation barrier not reached")
	close(release)
	<-renewed
	waitRenewalSignal(t, h.Context().Done(), "genuine refusal did not revoke")
	waitRenewalSignal(t, released, "genuine renewal refusal withheld permit")
	source.unblock()
	if err := <-terminal; !errors.Is(err, executor.ErrLeaseLost) || source.calls.Load() != 0 {
		t.Errorf("genuine renewal refusal allowed terminal submission: err=%v calls=%d", err, source.calls.Load())
	}
	if h.Context().Err() == nil {
		t.Error("genuine renewal refusal did not revoke during join")
	}
}
