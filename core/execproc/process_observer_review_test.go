//go:build linux || darwin

package execproc

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// reviewCleanupBound is deliberately larger than the production cleanup
// budget (2s) so the bound itself is not the variable under test.
const reviewCleanupBound = 4 * time.Second

// blockingCensusProbe ignores its context: the bound must not depend on probe
// cooperation.
type blockingCensusProbe struct {
	release chan struct{}
	once    sync.Once
	leader  ProcessIdentity
}

func (p *blockingCensusProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	return ProcessIdentity{PID: pid, Group: pid, Birth: "review-birth"}, nil
}
func (p *blockingCensusProbe) Census(context.Context) ([]ProcessIdentity, error) {
	<-p.release
	return []ProcessIdentity{p.leader}, nil
}

// TestReviewBlockingCensusBoundedByCleanup proves a census that ignores its
// context cannot hang WaitObserved past its cleanup budget.
func TestReviewBlockingCensusBoundedByCleanup(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	id := ProcessIdentity{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "review-birth"}
	probe := &blockingCensusProbe{release: make(chan struct{}), leader: id}
	t.Cleanup(func() { probe.once.Do(func() { close(probe.release) }) })
	observer := &evidenceObserver{started: make(chan ProcessIdentity, 1)}
	done := make(chan struct{})
	close(done)
	tracked := &observedCommand{observer: observer, probe: probe, nonce: "review", leader: id, owned: map[int]ProcessIdentity{id.PID: id}, stop: func() {}, done: done}
	observedCommands.Store(cmd, tracked)

	result := make(chan error, 1)
	go func() { result <- WaitObserved(t.Context(), cmd) }()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("blocking census was not reported unavailable")
		}
	case <-time.After(reviewCleanupBound):
		t.Fatal("WaitObserved hung on a census that ignores its context")
	}
	observer.mu.Lock()
	evidence := observer.evidence
	observer.mu.Unlock()
	if evidence.DrainKnown || !strings.HasPrefix(evidence.Reason, "process census unavailable") || !strings.Contains(evidence.Reason, "post_join_sample_error=1") {
		t.Fatalf("unsafe blocking-census evidence: %+v", evidence)
	}
}

// TestReviewCensusFailureKeepsOwned proves unresolved identities survive a
// census failure: lack of a successful absence proof cannot retire them.
func TestReviewCensusFailureKeepsOwned(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leader := ProcessIdentity{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "leader-birth"}
	child := ProcessIdentity{PID: cmd.Process.Pid + 1, ParentPID: leader.PID, Group: leader.Group, Birth: "child-birth"}
	observer := &deadlineEvidenceObserver{}
	done := make(chan struct{})
	close(done)
	tracked := &observedCommand{observer: observer, probe: censusFailureProbe{}, nonce: "review", leader: leader, owned: map[int]ProcessIdentity{leader.PID: leader, child.PID: child}, stop: func() {}, done: done}
	observedCommands.Store(cmd, tracked)

	_ = WaitObserved(t.Context(), cmd)
	got := map[int]ProcessIdentity{}
	for _, p := range observer.evidence.Owned {
		got[p.PID] = p
	}
	if len(got) != 2 || got[leader.PID] != leader || got[child.PID] != child {
		t.Fatalf("census failure lost unresolved identities: %+v", observer.evidence.Owned)
	}
}

// TestReviewSignalExitedGroupIsSuccess proves an already-exited owned group is
// a successful kill, while real signal errors still survive.
func TestReviewSignalExitedGroupIsSuccess(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	signalled, err := signalStartedGroup(cmd, func(int, syscall.Signal) error { return syscall.ESRCH })
	if !signalled || err != nil {
		t.Fatalf("exited group treated as failure: signalled=%v err=%v", signalled, err)
	}
	signalled, err = signalStartedGroup(cmd, func(int, syscall.Signal) error { return syscall.EPERM })
	if !signalled || !errors.Is(err, syscall.EPERM) {
		t.Fatalf("real signal error lost: signalled=%v err=%v", signalled, err)
	}
}

// countingProbe counts census calls and returns the launched leader row.
type countingProbe struct {
	pid   atomic.Int64
	calls atomic.Int64
}

func (p *countingProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	p.pid.Store(int64(pid))
	return ProcessIdentity{PID: pid, Group: pid, Birth: "counting-birth"}, nil
}
func (p *countingProbe) Census(context.Context) ([]ProcessIdentity, error) {
	p.calls.Add(1)
	pid := int(p.pid.Load())
	return []ProcessIdentity{{PID: pid, Group: pid, Birth: "counting-birth"}}, nil
}

// TestReviewObserverStopsWhenContextEnds proves polling ends with the command
// context instead of running until WaitObserved is (never) called.
func TestReviewObserverStopsWhenContextEnds(t *testing.T) {
	probe := &countingProbe{}
	observer := &evidenceObserver{started: make(chan ProcessIdentity, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := StartObserved(WithProcessIdentityProbe(WithProcessObserver(ctx, observer), probe), cmd); err != nil {
		t.Fatal(err)
	}
	defer func() {
		observedCommands.Delete(cmd)
		_ = cmd.Wait()
	}()
	value, ok := observedCommands.Load(cmd)
	if !ok {
		t.Fatal("observer did not track the command")
	}
	tracked := value.(*observedCommand)
	cancel()
	select {
	case <-tracked.done:
	case <-time.After(5 * time.Second):
		t.Fatal("observer still polling after context ended")
	}
	after := probe.calls.Load()
	for i := 0; i < 100; i++ {
		runtime.Gosched()
	}
	if got := probe.calls.Load(); got != after {
		t.Fatalf("observer kept polling after done: calls %d -> %d", after, got)
	}
}

// exitedCensusProbe reports every owned process gone, so WaitObserved drains
// and evidence.Owned comes from the successful-sample path.
type exitedCensusProbe struct{}

func (exitedCensusProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	return ProcessIdentity{PID: pid, Group: pid, Birth: "exited-birth"}, nil
}
func (exitedCensusProbe) Census(context.Context) ([]ProcessIdentity, error) { return nil, nil }

// TestReviewOwnedOrderedDeterministically proves evidence.Owned does not leak
// Go map iteration order.
func TestReviewOwnedOrderedDeterministically(t *testing.T) {
	pids := []int{641, 50, 7, 23}
	for i := 0; i < 20; i++ {
		cmd := exec.Command("/bin/sh", "-c", "exit 0")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		leader := ProcessIdentity{PID: pids[0], Group: pids[0], Birth: "leader-birth"}
		owned := map[int]ProcessIdentity{}
		var rows []ProcessIdentity
		for _, pid := range pids {
			owned[pid] = ProcessIdentity{PID: pid, Group: leader.Group, Birth: "birth"}
			// Zombies permit drain but remain in the residual roster. Testing
			// absence here would reduce ordering coverage to a single anchor.
			row := owned[pid]
			row.Zombie = true
			rows = append(rows, row)
		}
		observer := &deadlineEvidenceObserver{}
		done := make(chan struct{})
		close(done)
		tracked := &observedCommand{observer: observer, probe: &descendantProbe{rows: rows}, nonce: "review", leader: leader, owned: owned, stop: func() {}, done: done}
		observedCommands.Store(cmd, tracked)
		if err := WaitObserved(t.Context(), cmd); err != nil || !observer.evidence.DrainKnown {
			t.Fatalf("exited group did not drain: err=%v evidence=%+v", err, observer.evidence)
		}
		if len(observer.evidence.Owned) != len(pids) {
			t.Fatalf("owned length = %d, want %d", len(observer.evidence.Owned), len(pids))
		}
		for j := 1; j < len(observer.evidence.Owned); j++ {
			if observer.evidence.Owned[j-1].PID > observer.evidence.Owned[j].PID {
				t.Fatalf("owned not sorted by PID: %+v", observer.evidence.Owned)
			}
		}
	}
}
