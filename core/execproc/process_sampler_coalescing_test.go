//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"sync"
	"testing"
	"time"
)

func coalescingCommand(t *testing.T, s *ProcessCensusSampler) (*observedCommand, func() (ProcessEvidence, error)) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish; exit 0")
	cmd.Stdin = r
	ConfigureCommand(cmd)
	observer := &deadlineEvidenceObserver{}
	if err := StartObserved(WithProcessIdentityProbe(WithProcessObserver(ctx, observer), samplerTestProbe{s}), cmd); err != nil {
		_ = r.Close()
		_ = w.Close()
		t.Fatal(err)
	}
	value, _ := observedCommands.Load(cmd)
	tracked := value.(*observedCommand)
	samplerWait(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.subscribers[tracked] != nil })
	var once sync.Once
	var waitErr error
	finish := func() (ProcessEvidence, error) {
		once.Do(func() {
			_, _ = fmt.Fprintln(w, "finish")
			waitErr = WaitObserved(ctx, cmd)
			_ = r.Close()
			_ = w.Close()
		})
		return observer.evidence, waitErr
	}
	t.Cleanup(func() { _, _ = finish() })
	return tracked, finish
}

func TestSamplerSlowSubscriberCoalesces(t *testing.T) {
	s, clock, source := samplerFixture(t)
	slow, finish := coalescingCommand(t, s)
	fast := samplerCommand(t, s)
	blocked := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(blocked) }) })
	entered := make(chan struct{}, 1)
	source.mu.Lock()
	source.blockPID, source.block, source.entered = slow.leader.PID, blocked, entered
	source.mu.Unlock()
	s.mu.Lock()
	sub := s.subscribers[slow]
	fastSub := s.subscribers[fast]
	s.mu.Unlock()
	clock.afterFire = nil
	clock.advance(5 * time.Millisecond)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("slow projection did not enter")
	}
	// Only frame 2 contains a child; only frame 3 contains a failure. Neither
	// is sampled by the blocked subscriber once a newer pending frame exists.
	for frame := 2; frame <= 5; frame++ {
		samplerWait(t, func() bool { return fastSub.pending.Load() == 0 })
		source.mu.Lock()
		source.child = frame == 2
		source.failure = nil
		if frame == 3 {
			source.failure = errors.New("unprojected incomplete frame")
		}
		source.mu.Unlock()
		clock.advance(5 * time.Millisecond)
	}
	samplerWait(t, func() bool { return fastSub.pending.Load() == 0 })
	source.mu.Lock()
	fastSeen := append([]int(nil), source.seen[fast.leader.PID]...)
	source.mu.Unlock()
	if !reflect.DeepEqual(fastSeen, []int{1, 2, 4, 5}) {
		t.Fatalf("fast subscriber stopped progressing: %v", fastSeen)
	}
	release.Do(func() { close(blocked) })
	samplerWait(t, func() bool { return !sub.active.Load() || sub.pending.Load() == 0 })
	evidence, err := finish()
	if err != nil || !evidence.DrainKnown {
		t.Fatalf("queued frames prevented fresh post-join drain: err=%v evidence=%+v", err, evidence)
	}
	source.mu.Lock()
	seen := append([]int(nil), source.seen[slow.leader.PID]...)
	source.mu.Unlock()
	if !reflect.DeepEqual(seen, []int{1, 5}) {
		t.Fatalf("projected sequences=%v, want first in-flight then newest only [1 5]", seen)
	}
	slow.mu.Lock()
	defer slow.mu.Unlock()
	if slow.unknown || slow.issues["sampler_mailbox_overflow"].count != 0 || slow.issues["periodic_sample_error"].count != 0 {
		t.Fatalf("unprojected frames contributed uncertainty: %+v", slow.issues)
	}
	if len(slow.owned) != 1 {
		t.Fatalf("unsampled child contributed ownership: %+v", slow.owned)
	}
}

func TestSamplerIncompleteCensusStillFailsClosed(t *testing.T) {
	s, clock, source := samplerFixture(t)
	_, finish := coalescingCommand(t, s)
	source.mu.Lock()
	source.failure = errors.New("incomplete census")
	source.mu.Unlock()
	clock.advance(5 * time.Millisecond)
	evidence, err := finish()
	if err == nil || evidence.DrainKnown {
		t.Fatalf("incomplete sampled census claimed drain: err=%v evidence=%+v", err, evidence)
	}
}

func TestSamplerCancelledRejectsQueuedAndLateProjection(t *testing.T) {
	s, clock, source := samplerFixture(t)
	tracked, finish := coalescingCommand(t, s)
	blocked := make(chan struct{})
	entered := make(chan struct{}, 1)
	t.Cleanup(func() { close(blocked) })
	source.mu.Lock()
	source.blockPID, source.block, source.entered = tracked.leader.PID, blocked, entered
	source.mu.Unlock()
	clock.afterFire = nil
	clock.advance(5 * time.Millisecond)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("projection did not enter")
	}
	source.mu.Lock()
	source.child = true
	source.mu.Unlock()
	clock.advance(5 * time.Millisecond) // A child-bearing frame remains queued.
	tracked.stop()
	select {
	case <-tracked.done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled subscription did not stop")
	}
	tracked.mu.Lock()
	if len(tracked.owned) != 1 || tracked.unknown || tracked.issues["sampler_stale_result"].count == 0 || tracked.issues["sampler_fenced"].count == 0 {
		t.Errorf("cancellation did not fence results without uncertainty: owned=%v issues=%v", tracked.owned, tracked.issues)
	}
	tracked.mu.Unlock()
	source.mu.Lock()
	seen := append([]int(nil), source.seen[tracked.leader.PID]...)
	source.mu.Unlock()
	if !reflect.DeepEqual(seen, []int{1}) {
		t.Fatalf("projected a queued frame after cancellation: %v", seen)
	}
	evidence, err := finish()
	if err != nil || !evidence.DrainKnown {
		t.Fatalf("stop cancellation latched uncertainty: err=%v evidence=%+v", err, evidence)
	}
}

type coalescingSnapshotFunc func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error)

func (f coalescingSnapshotFunc) Census(ctx context.Context, scope ProcessCensusScope) ([]ProcessIdentity, error) {
	return f(ctx, scope)
}

func TestSamplerProjectedIncompleteCensusStillFailsClosed(t *testing.T) {
	s, _, _ := samplerFixture(t)
	tracked, finish := coalescingCommand(t, s)
	s.mu.Lock()
	sub := s.subscribers[tracked]
	s.mu.Unlock()
	var last uint64
	sub.apply(censusDelivery{sequence: 1, snapshot: coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) {
		return nil, errors.New("unverifiable projected census")
	})}, &last)
	evidence, err := finish()
	if err == nil || evidence.DrainKnown {
		t.Fatalf("projection failure claimed drain: err=%v evidence=%+v", err, evidence)
	}
}

func TestSamplerLateProjectionAfterStopRejected(t *testing.T) {
	s, _, _ := samplerFixture(t)
	tracked, finish := coalescingCommand(t, s)
	s.mu.Lock()
	sub := s.subscribers[tracked]
	s.mu.Unlock()
	entered, release, returned, applied := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	go func() {
		var last uint64
		sub.apply(censusDelivery{sequence: 1, snapshot: coalescingSnapshotFunc(func(_ context.Context, scope ProcessCensusScope) ([]ProcessIdentity, error) {
			close(entered)
			<-release // Deliberately ignore cancellation, returning a late child.
			close(returned)
			return []ProcessIdentity{scope.Leader, {PID: scope.Leader.PID + 1000000, ParentPID: scope.Leader.PID, Birth: "late"}}, nil
		})}, &last)
		close(applied)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("projection did not enter")
	}
	tracked.stop()
	select {
	case <-applied:
	case <-time.After(5 * time.Second):
		t.Fatal("ignored cancellation blocked delivery worker")
	}
	once.Do(func() { close(release) })
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("late projection did not return")
	}
	evidence, err := finish()
	if err != nil || !evidence.DrainKnown {
		t.Fatalf("late projection changed drain: err=%v evidence=%+v", err, evidence)
	}
	tracked.mu.Lock()
	defer tracked.mu.Unlock()
	if len(tracked.owned) != 1 || tracked.unknown || tracked.issues["sampler_stale_result"].count == 0 {
		t.Fatalf("late projection was not rejected: owned=%v issues=%v", tracked.owned, tracked.issues)
	}
}
