package worker

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// reviewStubGateRunner records whether RunGates reached the wrapped runner.
type reviewStubGateRunner struct {
	mu    sync.Mutex
	calls int
}

func (s *reviewStubGateRunner) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	return &gate.RunResult{Accepted: true}, nil
}
func (s *reviewStubGateRunner) called() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// TestReviewRuntimeGateRunnerRefusesNilLease pins that wrapping refuses a
// missing admitted lease instead of dereferencing it.
func TestReviewRuntimeGateRunnerRefusesNilLease(t *testing.T) {
	stub := &reviewStubGateRunner{}
	var runner executor.GateRunnerIface
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("nil lease panicked: %v", r)
			}
		}()
		runner = newRuntimeGateRunner(nil, stub, nil, &WorkflowRunner{managedWorkspace: true})
	}()
	if _, err := runner.RunGates(t.Context(), nil, gate.StageOutput{}); err == nil {
		t.Fatal("nil lease admitted gate evaluation")
	} else {
		var recovery *executor.WorkspaceResultRecoveryError
		if !errors.As(err, &recovery) {
			t.Fatalf("nil lease refusal is not a typed recovery: %T: %v", err, err)
		}
	}
	if stub.called() != 0 {
		t.Fatalf("wrapped runner ran without admitted lease: calls=%d", stub.called())
	}
	// Control: an unmanaged pass-through needs no lease.
	if got := newRuntimeGateRunner(nil, stub, nil, nil); got != stub {
		t.Fatalf("unmanaged passthrough replaced the runner: %T", got)
	}
}

// TestReviewObservationHoldReleasedAfterDrainFailure pins that a close whose
// drain is unconfirmed still releases the workspace observation hold once the
// blocked sink finishes. The finding that a nil subscription could leak the
// hold is unreachable: a subscription is never deleted.
func TestReviewObservationHoldReleasedAfterDrainFailure(t *testing.T) {
	ref := executor.LeaseRef{Token: "review-hold", Generation: "1"}
	root := t.TempDir()
	o := newLeaseRenewalObserver()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce, enteredOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	closeFn, err := o.subscribeContext(context.Background(), time.Minute, ref, func(context.Context, LeaseRenewal) error {
		enteredOnce.Do(func() { close(entered) })
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.record(LeaseRenewal{Lease: ref, ServerTime: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("sink never entered")
	}
	p := &leaseWorkspaceProvisioner{handle: &LeaseHandle{binding: executor.LeaseBinding{Lease: ref}}, observer: o, close: closeFn, workspace: &executor.Workspace{RootDir: root}}
	if err := p.closeObservation(); err == nil {
		t.Fatal("unconfirmed drain reported success")
	}
	o.mu.Lock()
	s := o.subscriptions[ref]
	o.mu.Unlock()
	if s == nil {
		t.Fatal("subscription was deleted, so the release has nothing to await")
	}
	if !executor.WorktreeRecordActivityStale(root) {
		t.Fatal("hold was not active while the drain was unconfirmed")
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
		t.Fatal("subscription did not finish after the sink returned")
	}
	deadline := time.Now().Add(3 * time.Second)
	for executor.WorktreeRecordActivityStale(root) {
		if time.Now().After(deadline) {
			t.Fatal("observation hold was not released after the drain finished")
		}
		runtime.Gosched()
	}
}
