//go:build unix

package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type resultJoinOnly func() error

func (join resultJoinOnly) ReconcileWorkspaceResult(context.Context, *executor.Workspace, executor.LeaseRef) error {
	return join()
}

func TestWorkspaceResultLatchedBlockedRecorderUsesReadinessBudget(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	s := newResultHeldState(t)
	scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
	defer resultCloseHeld(p, s)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	resultPark(t, c, clock, s)
	close(s.fail)
	<-s.failed
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("recording failure did not latch")
	}
	start := time.Now()
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	projected := executor.PreserveWorkspaceResultReconciler(scoped, resultJoinOnly(join))
	done := make(chan error, 1)
	go func() { done <- executor.ReconcileWorkspaceResult(h.Context(), projected, ws, h.binding.Lease) }()
	guard := time.NewTimer(executor.TerminalDrainBudget + time.Second)
	defer guard.Stop()
	select {
	case err = <-done:
	case <-guard.C:
		// Cleanup only after the negative oracle fired; it cannot make the test pass.
		t.Error("readiness budget guard fired while the latched writer remained held")
		p.readiness.cancel()
		s.unblock()
		<-done
		return
	}
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected budget-bound recovery refusal, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > executor.TerminalDrainBudget+time.Second {
		t.Fatalf("recovery exceeded readiness budget: %v", elapsed)
	}
	if err := h.Check(); err != nil {
		t.Fatalf("authority failed instead of readiness budget: %v", err)
	}
	select {
	case <-s.release:
		t.Fatal("writer was released before budget refusal")
	default:
	}
	if h.Context().Err() != nil {
		t.Fatal("external cancellation drove readiness refusal")
	}
	if s.recordCalls.Load() != 2 {
		t.Fatal("another writer started while recording remained unjoined")
	}
}

func TestWorkspaceResultLateLatchRefusesWithoutRejoin(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	s := newResultHeldState(t)
	scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
	defer resultCloseHeld(p, s)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	resultPark(t, c, clock, s)
	if executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("cutoff was not healthy")
	}
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	frontier, closed := c.observer.recordingFrontier(h.binding.Lease)
	if !closed || frontier == 0 {
		t.Fatal("physical admission did not close before late failure")
	}
	calls := s.recordCalls.Load()
	close(s.fail)
	<-s.failed
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("late failure did not publish stale evidence")
	}
	projected := executor.PreserveWorkspaceResultReconciler(scoped, resultJoinOnly(join))
	done := make(chan error, 1)
	go func() { done <- executor.ReconcileWorkspaceResult(h.Context(), projected, ws, h.binding.Lease) }()
	guard := time.NewTimer(time.Second)
	defer guard.Stop()
	select {
	case err = <-done:
	case <-guard.C:
		t.Error("late latch joined the held recorder after healthy cutoff")
		s.unblock()
		<-done
		return
	}
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected existing stale refusal without a join, got %v", err)
	}
	if s.recordCalls.Load() != calls {
		t.Fatal("late latch started a recording replay")
	}
	select {
	case <-s.release:
		t.Fatal("late latch required writer release")
	default:
	}
}
