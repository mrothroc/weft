//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
)

type samplerTestTimer struct {
	clock   *samplerTestClock
	at      time.Time
	f       func()
	stopped bool
}

func (t *samplerTestTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	old := t.stopped
	t.stopped = true
	return !old
}

type samplerTestClock struct {
	mu        sync.Mutex
	now       time.Time
	timers    []*samplerTestTimer
	afterFire func()
}

func (c *samplerTestClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *samplerTestClock) AfterFunc(d time.Duration, f func()) censusTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &samplerTestTimer{clock: c, at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return t
}
func (c *samplerTestClock) advance(d time.Duration) {
	end := c.Now().Add(d)
	for {
		c.mu.Lock()
		var next *samplerTestTimer
		for _, t := range c.timers {
			if !t.stopped && !t.at.After(end) && (next == nil || t.at.Before(next.at)) {
				next = t
			}
		}
		if next == nil {
			c.now = end
			c.mu.Unlock()
			return
		}
		c.now = next.at
		next.stopped = true
		c.mu.Unlock()
		next.f()
		if c.afterFire != nil {
			c.afterFire()
		}
	}
}

type samplerTestSource struct {
	mu       sync.Mutex
	reads    int
	seen     map[int][]int
	child    bool
	failure  error
	blockPID int
	block    <-chan struct{}
	entered  chan struct{}
}
type samplerTestSnapshot struct {
	source *samplerTestSource
	seq    int
	child  bool
}

func (p *samplerTestSource) Snapshot(context.Context, []ProcessCensusScope) (ProcessCensusSnapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return &samplerTestSnapshot{source: p, seq: p.reads, child: p.child}, p.failure
}
func (p *samplerTestSnapshot) Census(ctx context.Context, scope ProcessCensusScope) ([]ProcessIdentity, error) {
	p.source.mu.Lock()
	p.source.seen[scope.Leader.PID] = append(p.source.seen[scope.Leader.PID], p.seq)
	blockPID, block, entered := p.source.blockPID, p.source.block, p.source.entered
	p.source.mu.Unlock()
	if scope.Leader.PID == blockPID && block != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	rows := []ProcessIdentity{scope.Leader}
	if p.child {
		rows = append(rows, ProcessIdentity{PID: scope.Leader.PID + 1000000, ParentPID: scope.Leader.PID, Group: scope.Leader.Group, Birth: "child"})
	}
	return rows, nil
}

type samplerTestProbe struct{ sampler *ProcessCensusSampler }

func (p samplerTestProbe) ProcessCensusSampler() *ProcessCensusSampler { return p.sampler }
func (p samplerTestProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	return ProcessIdentity{PID: pid, Group: pid, Birth: "leader"}, nil
}
func (p samplerTestProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	scope, _ := CensusScopeFromContext(ctx)
	leader := scope.Leader
	leader.Zombie = true
	return []ProcessIdentity{leader}, nil
}

func samplerWait(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("sampler acknowledgement timeout")
		}
		runtime.Gosched()
	}
}
func samplerCommand(t *testing.T, s *ProcessCensusSampler) *observedCommand {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish; exit 0")
	cmd.Stdin = r
	ConfigureCommand(cmd)
	observer := &deadlineEvidenceObserver{}
	if err := StartObserved(WithProcessIdentityProbe(WithProcessObserver(ctx, observer), samplerTestProbe{s}), cmd); err != nil {
		cancel()
		t.Fatal(err)
	}
	value, _ := observedCommands.Load(cmd)
	tracked := value.(*observedCommand)
	samplerWait(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); _, ok := s.subscribers[tracked]; return ok })
	t.Cleanup(func() {
		_, _ = fmt.Fprintln(w, "finish")
		_ = WaitObserved(ctx, cmd)
		cancel()
		_ = r.Close()
		_ = w.Close()
	})
	return tracked
}
func samplerFixture(t *testing.T) (*ProcessCensusSampler, *samplerTestClock, *samplerTestSource) {
	clock := &samplerTestClock{now: time.Unix(1000, 0)}
	source := &samplerTestSource{seen: make(map[int][]int)}
	s := NewProcessCensusSampler(source)
	s.clock = clock
	clock.afterFire = func() {
		samplerWait(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.acquiring {
				return false
			}
			for _, sub := range s.subscribers {
				if sub.pending.Load() != 0 {
					return false
				}
			}
			return true
		})
	}
	return s, clock, source
}
func TestSamplerAdaptiveReadBudget(t *testing.T) {
	s, clock, source := samplerFixture(t)
	samplerCommand(t, s)
	clock.advance(time.Second)
	if source.reads != 200 {
		t.Fatalf("first second reads=%d want 200", source.reads)
	}
	before := source.reads
	clock.advance(time.Second)
	if got := source.reads - before; got > 10 {
		t.Fatalf("stable second full-table reads=%d want <=10 (baseline ~200)", got)
	}
}
func TestSamplerSharedSnapshot(t *testing.T) {
	s, clock, source := samplerFixture(t)
	a := samplerCommand(t, s)
	b := samplerCommand(t, s)
	clock.advance(5 * time.Millisecond)
	if source.reads != 1 {
		t.Fatalf("two commands full-table reads/tick=%d want 1", source.reads)
	}
	if source.seen[a.leader.PID][0] != source.seen[b.leader.PID][0] {
		t.Fatal("observers received different snapshots")
	}
}

func TestSamplerChangeAndFailureFastWindows(t *testing.T) {
	s, clock, source := samplerFixture(t)
	tracked := samplerCommand(t, s)
	clock.advance(2 * time.Second)
	for _, child := range []bool{true, false} {
		source.child = child
		clock.advance(100 * time.Millisecond)
		before := source.reads
		clock.advance(time.Second)
		if got := source.reads - before; got != 200 {
			t.Fatalf("owned membership change child=%v fast reads=%d want 200", child, got)
		}
		before = source.reads
		clock.advance(time.Second)
		if got := source.reads - before; got != 10 {
			t.Fatalf("stable reads=%d", got)
		}
	}
	source.failure = &CensusSnapshotUnavailableError{Err: syscall.EIO}
	clock.advance(100 * time.Millisecond)
	source.failure = nil
	before := source.reads
	clock.advance(time.Second)
	if got := source.reads - before; got != 200 {
		t.Fatalf("failure fast reads=%d want 200", got)
	}
	tracked.mu.Lock()
	outages := tracked.outages
	tracked.mu.Unlock()
	if outages != 1 {
		t.Fatalf("shared outage provenance=%d want 1", outages)
	}
}

func TestSamplerCapturedChildExitBeforeJoin(t *testing.T) {
	s, clock, source := samplerFixture(t)
	tracked := samplerCommand(t, s)
	source.child = true
	clock.advance(5 * time.Millisecond)
	childPID := tracked.leader.PID + 1000000
	tracked.mu.Lock()
	child, owned := tracked.owned[childPID]
	tracked.mu.Unlock()
	if !owned || child.Birth != "child" {
		t.Fatal("child not captured before exit")
	}
	// The child exits, but failed evidence cannot discharge its obligation.
	source.child = false
	source.failure = errors.New("incomplete census after exit")
	clock.advance(5 * time.Millisecond)
	tracked.mu.Lock()
	_, owned = tracked.owned[childPID]
	tracked.mu.Unlock()
	if !owned {
		t.Fatal("failed sample retired exited child")
	}
	source.failure = nil
	clock.advance(5 * time.Millisecond)
	tracked.mu.Lock()
	_, owned = tracked.owned[childPID]
	tracked.mu.Unlock()
	if owned {
		t.Fatal("complete absence did not retire child")
	}
	// Separate clean arm proves that a sampled pre-join exit still drains.
	clean := descendantTracker(&descendantProbe{})
	probe := clean.probe.(*descendantProbe)
	probe.rows = []ProcessIdentity{clean.leader, {PID: 4200, ParentPID: 4100, Group: 4200, Birth: "child"}}
	if _, err := clean.sample(t.Context()); err != nil {
		t.Fatal(err)
	}
	clean.probe = exitedCensusProbe{}
	if evidence := clean.drain(t.Context()); !evidence.Joined || !evidence.DrainKnown || len(evidence.Owned) != 1 {
		t.Fatalf("independent post-join absence proof: %+v", evidence)
	}
}

func TestSamplerLifecycleAndFastRegistration(t *testing.T) {
	s, clock, source := samplerFixture(t)
	first := samplerCommand(t, s)
	clock.advance(2 * time.Second)
	before := source.reads
	second := samplerCommand(t, s)
	clock.advance(5 * time.Millisecond)
	if source.reads-before != 1 {
		t.Fatalf("new fast registration did not wake sampler: reads=%d", source.reads-before)
	}
	second.stop()
	<-second.done
	first.stop()
	<-first.done
	s.mu.Lock()
	empty := len(s.subscribers) == 0
	s.mu.Unlock()
	if !empty {
		t.Fatal("last cancellation retained subscribers")
	}
	before = source.reads
	clock.advance(time.Second)
	if source.reads != before {
		t.Fatal("last subscriber left but sampler kept reading")
	}
	samplerCommand(t, s)
	before = source.reads
	clock.advance(5 * time.Millisecond)
	if source.reads-before != 1 {
		t.Fatal("new generation did not restart sampler")
	}
}

func TestSamplerCoalescingDoesNotWaitForObservationLock(t *testing.T) {
	s, clock, source := samplerFixture(t)
	slow := samplerCommand(t, s)
	fast := samplerCommand(t, s)
	blocked := make(chan struct{})
	entered := make(chan struct{}, 1)
	source.mu.Lock()
	source.blockPID = slow.leader.PID
	source.block = blocked
	source.entered = entered
	source.mu.Unlock()
	clock.afterFire = nil
	clock.advance(5 * time.Millisecond)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("projection did not enter")
	}
	for range 2 {
		samplerWait(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.subscribers[fast].pending.Load() == 0 })
		clock.advance(5 * time.Millisecond)
	}
	// Replacing a pending frame must not wait for the observation mutex.
	func() {
		slow.mu.Lock()
		defer slow.mu.Unlock()
		returned := make(chan struct{})
		go func() { clock.advance(5 * time.Millisecond); close(returned) }()
		select {
		case <-returned:
		case <-time.After(200 * time.Millisecond):
			t.Fatal("coalescing publisher blocked on observation mutex")
		}
	}()
	close(blocked)
	samplerWait(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.subscribers[slow] != nil && s.subscribers[slow].pending.Load() == 0
	})
	slow.mu.Lock()
	defer slow.mu.Unlock()
	if slow.unknown {
		t.Fatal("queued frames recorded uncertainty")
	}
}

func TestSamplerOverrunDropsMissedTicks(t *testing.T) {
	s, clock, _ := samplerFixture(t)
	tracked := descendantTracker(&descendantProbe{})
	now := clock.Now()
	s.subscribers[tracked] = &censusSubscription{fastUntil: now.Add(time.Second)}
	s.last = now.Add(-7 * time.Millisecond)
	s.mu.Lock()
	s.armLocked()
	s.mu.Unlock()
	clock.mu.Lock()
	at := clock.timers[len(clock.timers)-1].at
	clock.mu.Unlock()
	if !at.After(now) || at.Sub(now) > 5*time.Millisecond {
		t.Fatalf("overrun queued immediate catch-up: next=%s now=%s", at, now)
	}
	s.timer.Stop()
}
