//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type reapObserver struct {
	mu       sync.Mutex
	calls    int
	evidence ProcessEvidence
}

func (*reapObserver) BeforeStart(context.Context, string) error      { return nil }
func (*reapObserver) Started(context.Context, ProcessIdentity) error { return nil }
func (o *reapObserver) Finished(_ context.Context, e ProcessEvidence) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls++
	o.evidence = e
	return nil
}
func (o *reapObserver) result() (int, ProcessEvidence) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls, o.evidence
}

type reapProbe struct {
	mu          sync.Mutex
	rows        []ProcessIdentity
	scopes      []ProcessCensusScope
	signals     []ProcessIdentity
	absent      bool
	absentCalls atomic.Int64
}

func (p *reapProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	id := ProcessIdentity{PID: pid, Group: pid, Birth: "leader"}
	p.setRows([]ProcessIdentity{id})
	return id, nil
}
func (p *reapProbe) setRows(rows []ProcessIdentity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows = append([]ProcessIdentity(nil), rows...)
}
func (p *reapProbe) setAbsent(absent bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.absent = absent
}
func (p *reapProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	scope, _ := CensusScopeFromContext(ctx)
	p.scopes = append(p.scopes, scope)
	return append([]ProcessIdentity(nil), p.rows...), nil
}
func (p *reapProbe) SignalOwned(_ context.Context, id ProcessIdentity) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.signals = append(p.signals, id)
	for i, row := range p.rows {
		if row.PID == id.PID {
			p.rows = append(p.rows[:i], p.rows[i+1:]...)
			break
		}
	}
	return nil
}

// Absent reports the independent single-PID existence probe, not a scoped
// census. Tests drive it explicitly so an omitted census row is never mistaken
// for a definitive reap.
func (p *reapProbe) Absent(_ context.Context, id ProcessIdentity) (bool, error) {
	p.absentCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.absent, nil
}

type reapSamplerProbe struct {
	*reapProbe
	sampler *ProcessCensusSampler
}

func (p reapSamplerProbe) ProcessCensusSampler() *ProcessCensusSampler { return p.sampler }

type reapFrame struct {
	snapshot ProcessCensusSnapshot
	err      error
	entered  chan struct{}
	release  <-chan struct{}
}
type reapSource struct {
	frames chan reapFrame
	calls  atomic.Int64
}

func (s *reapSource) Snapshot(ctx context.Context, _ []ProcessCensusScope) (ProcessCensusSnapshot, error) {
	s.calls.Add(1)
	select {
	case f := <-s.frames:
		if f.entered != nil {
			close(f.entered)
			<-f.release
		} // Deliberate uncooperative acquisition for generation fencing.
		return f.snapshot, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type reapFixture struct {
	cmd      *exec.Cmd
	tracked  *observedCommand
	observer *reapObserver
	probe    *reapProbe
	sampler  *ProcessCensusSampler
	clock    *samplerTestClock
	source   *reapSource
	cancel   context.CancelFunc
	input    *os.File
	waitOnce sync.Once
	waitDone chan struct{}
	waitErr  error
}

func newReapFixture(t *testing.T, stdout io.Writer, shared bool) *reapFixture {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	f := &reapFixture{probe: &reapProbe{}, observer: &reapObserver{}, cancel: cancel, input: w, waitDone: make(chan struct{})}
	var probe ProcessIdentityProbe = f.probe
	if shared {
		f.sampler, f.clock, _ = samplerFixture(t)
		f.source = &reapSource{frames: make(chan reapFrame, 4)}
		f.sampler.source = f.source
		probe = reapSamplerProbe{f.probe, f.sampler}
	}
	f.cmd = exec.CommandContext(context.Background(), "/bin/sh", "-c", "printf ready; read finish; exit 0")
	f.cmd.Stdin = r
	f.cmd.Stdout = stdout
	ConfigureCommand(f.cmd)
	if err := StartObserved(WithProcessIdentityProbe(WithProcessObserver(ctx, f.observer), probe), f.cmd); err != nil {
		cancel()
		_ = r.Close()
		_ = w.Close()
		t.Fatal(err)
	}
	value, _ := observedCommands.Load(f.cmd)
	f.tracked = value.(*observedCommand)
	t.Cleanup(func() {
		cancel()
		f.tracked.stop()
		reapAwait(t, f.tracked.done, "cleanup observation stop")
		_ = w.Close()
		_ = f.wait(false)
		_ = r.Close()
		observedCommands.CompareAndDelete(f.cmd, f.tracked)
	})
	if shared {
		samplerWait(t, func() bool { return f.subscribers() == 1 })
	}
	return f
}
func (f *reapFixture) subscribers() int {
	f.sampler.mu.Lock()
	defer f.sampler.mu.Unlock()
	return len(f.sampler.subscribers)
}
func (f *reapFixture) wait(observed bool) error {
	f.waitOnce.Do(func() {
		if observed {
			f.waitErr = WaitObserved(context.Background(), f.cmd)
		} else {
			f.waitErr = f.cmd.Wait()
		}
		close(f.waitDone)
	})
	<-f.waitDone
	return f.waitErr
}
func (f *reapFixture) end(t *testing.T) {
	t.Helper()
	if _, err := fmt.Fprintln(f.input, "finish"); err != nil {
		t.Fatal(err)
	}
}
func (f *reapFixture) frame(rows []ProcessIdentity, err error) {
	f.source.frames <- reapFrame{snapshot: coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) { return rows, err })}
	f.clock.advance(5 * time.Millisecond)
}
func reapAwait(t *testing.T, ch <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal(message)
	}
}

// reapWaitFor polls cond to its deadline instead of sleeping a fixed interval,
// so a reclamation that never lands fails the test rather than passing on a
// lucky timing.
func reapWaitFor(t *testing.T, cond func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(message)
}
func (f *reapFixture) retained(t *testing.T) {
	t.Helper()
	if v, ok := observedCommands.Load(f.cmd); !ok || v != f.tracked {
		t.Fatal("observation entry lost")
	}
}
func (f *reapFixture) noFinished(t *testing.T) {
	t.Helper()
	if n, e := f.observer.result(); n != 0 {
		t.Fatalf("release delivered Finished: calls=%d evidence=%+v", n, e)
	}
}
func (f *reapFixture) releaseBare(t *testing.T) {
	t.Helper()
	f.end(t)
	if err := f.wait(false); err != nil {
		t.Fatal(err)
	}
	f.frame(nil, nil)
	reapAwait(t, f.tracked.done, "complete absence did not stop polling after bare Wait")
	if f.subscribers() != 0 {
		t.Fatal("released observer retained subscription")
	}
	if _, ok := observedCommands.Load(f.cmd); ok {
		t.Fatal("complete absence retained reaped command entry")
	}
	f.noFinished(t)
}

func TestObservedReapBareWait(t *testing.T) {
	f := newReapFixture(t, nil, true)
	leader := f.tracked.leader
	leader.Zombie = true
	child := ProcessIdentity{PID: leader.PID + 1000000, ParentPID: leader.PID, Group: leader.Group, Birth: "child"}
	f.frame([]ProcessIdentity{leader, child}, nil)
	f.retained(t)
	f.releaseBare(t)
	if got := f.tracked.ownedSnapshot(); len(got) != 2 {
		t.Fatalf("release retired descendant obligations: %+v", got)
	}
	before := f.source.calls.Load()
	f.clock.advance(time.Second)
	if f.source.calls.Load() != before {
		t.Fatal("released observer acquired again")
	}
}
func TestObservedReapLateWait(t *testing.T) {
	f := newReapFixture(t, nil, true)
	f.releaseBare(t)
	want := f.cmd.Wait()
	got := WaitObserved(context.Background(), f.cmd)
	if want == nil || got == nil || got.Error() != want.Error() {
		t.Fatalf("late wait differs from unknown command: got %v want %v", got, want)
	}
	f.noFinished(t)
}

type reapBlockedWriter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *reapBlockedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}
func TestObservedReapMidWait(t *testing.T) {
	writer := &reapBlockedWriter{entered: make(chan struct{}), release: make(chan struct{})}
	f := newReapFixture(t, writer, true)
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(writer.release) }) })
	reapAwait(t, writer.entered, "copy barrier not entered")
	leader := f.tracked.leader
	parent := ProcessIdentity{PID: leader.PID + 1000000, ParentPID: leader.PID, Group: leader.Group, Birth: "parent"}
	late := ProcessIdentity{PID: leader.PID + 1000001, ParentPID: parent.PID, Group: leader.PID + 1000001, Birth: "late"}
	f.frame([]ProcessIdentity{leader, parent}, nil)
	go func() { _ = f.wait(true) }()
	samplerWait(t, func() bool { f.tracked.mu.Lock(); defer f.tracked.mu.Unlock(); return f.tracked.joining })
	f.end(t)
	f.probe.setRows([]ProcessIdentity{parent, late})
	f.frame([]ProcessIdentity{parent, late}, nil)
	reapAwait(t, f.tracked.done, "complete absence did not stop polling mid-Wait")
	f.retained(t)
	f.noFinished(t)
	if got := f.tracked.ownedSnapshot(); len(got) != 3 {
		t.Fatalf("last-frame descendants lost before cleanup: %+v", got)
	}
	select {
	case <-f.waitDone:
		t.Fatal("Wait escaped copy barrier")
	default:
	}
	release.Do(func() { close(writer.release) })
	reapAwait(t, f.waitDone, "WaitObserved did not finish")
	if f.waitErr != nil {
		t.Fatal(f.waitErr)
	}
	n, e := f.observer.result()
	if n != 1 || !e.Joined || !e.DrainKnown {
		t.Fatalf("normal evidence lost: calls=%d evidence=%+v", n, e)
	}
	f.probe.mu.Lock()
	defer f.probe.mu.Unlock()
	if len(f.probe.scopes) != 3 || len(f.probe.signals) != 2 || len(f.probe.scopes[2].Owned) != 3 {
		t.Fatalf("fresh cleanup skipped last frame: scopes=%+v signals=%+v", f.probe.scopes, f.probe.signals)
	}
}
func TestObservedReapNonProof(t *testing.T) {
	for _, kind := range []string{"live", "zombie", "reuse", "missing_birth", "partial", "outage", "stale_scope"} {
		t.Run(kind, func(t *testing.T) {
			f := newReapFixture(t, nil, true)
			id := f.tracked.leader
			var rows []ProcessIdentity
			var err error
			switch kind {
			case "live":
				rows = []ProcessIdentity{id}
			case "zombie":
				id.Zombie = true
				rows = []ProcessIdentity{id}
			case "reuse":
				id.Birth = "replacement"
				rows = []ProcessIdentity{id}
			case "missing_birth":
				id.Birth = ""
				rows = []ProcessIdentity{id}
			case "partial":
				err = errors.New("incomplete census")
			case "outage":
				err = &CensusSnapshotUnavailableError{Err: syscall.EIO}
			case "stale_scope":
				err = ErrCensusScopeStale
			}
			f.frame(rows, err)
			f.retained(t)
			f.noFinished(t)
			if f.subscribers() != 1 {
				t.Fatal("non-proof stopped observation")
			}
			if kind == "reuse" {
				f.tracked.mu.Lock()
				unknown := f.tracked.unknown
				f.tracked.mu.Unlock()
				if !unknown {
					t.Fatal("birth conflict lost uncertainty")
				}
			}
		})
	}
}
func TestObservedReapContextResidual(t *testing.T) {
	f := newReapFixture(t, nil, true)
	f.cancel()
	reapAwait(t, f.tracked.done, "cancel did not stop observation")
	f.retained(t)
	if f.subscribers() != 0 {
		t.Fatal("cancel retained subscriber")
	}
	f.end(t)
	if err := f.wait(false); err != nil {
		t.Fatal(err)
	}
	before := f.source.calls.Load()
	f.clock.advance(time.Second)
	f.retained(t)
	f.noFinished(t)
	if f.source.calls.Load() != before {
		t.Fatal("cancelled observation resumed polling")
	}
}
func TestObservedReapPostCancelFreshCensus(t *testing.T) {
	f := newReapFixture(t, nil, true)
	leader := f.tracked.leader
	parent := ProcessIdentity{PID: leader.PID + 1000000, ParentPID: leader.PID, Group: leader.Group, Birth: "parent"}
	f.frame([]ProcessIdentity{leader, parent}, nil)
	f.cancel()
	reapAwait(t, f.tracked.done, "cancel did not stop observation")
	late := ProcessIdentity{PID: leader.PID + 1000001, ParentPID: parent.PID, Group: leader.PID + 1000001, Birth: "late"}
	f.probe.setRows([]ProcessIdentity{parent, late})
	f.end(t)
	if err := f.wait(true); err != nil {
		t.Fatal(err)
	}
	n, e := f.observer.result()
	if n != 1 || !e.Joined || !e.DrainKnown {
		t.Fatalf("fresh post-cancel evidence lost: calls=%d evidence=%+v", n, e)
	}
	f.probe.mu.Lock()
	defer f.probe.mu.Unlock()
	if len(f.probe.scopes) != 3 || len(f.probe.signals) != 2 || len(f.probe.scopes[2].Owned) != 3 {
		t.Fatalf("late child not covered by fresh proof: scopes=%+v signals=%+v", f.probe.scopes, f.probe.signals)
	}
}

// A bare cmd.Wait after the observation context ended must still reclaim the
// map entry once the leader is provably gone, without any drain claim. The
// test observes removal through the map under a deadline, never a fixed sleep.
func TestObservedReapCancelledBareWaitAbsence(t *testing.T) {
	f := newReapFixture(t, nil, true)
	f.cancel()
	reapAwait(t, f.tracked.done, "cancel did not stop observation")
	f.retained(t)
	f.end(t)
	if err := f.wait(false); err != nil {
		t.Fatal(err)
	}
	// The reap makes the single-PID existence probe report the leader gone.
	f.probe.setAbsent(true)
	reapWaitFor(t, func() bool { _, ok := observedCommands.Load(f.cmd); return !ok }, "cancelled bare Wait entry not reclaimed")
	f.noFinished(t)
	if f.subscribers() != 0 {
		t.Fatal("reclamation left a subscription")
	}
}

// An unreaped zombie still holds its PID, so the entry must stay even after the
// observation context ended and a bare Wait returned.
func TestObservedReapCancelledBareWaitZombieRetained(t *testing.T) {
	f := newReapFixture(t, nil, true)
	f.cancel()
	reapAwait(t, f.tracked.done, "cancel did not stop observation")
	f.retained(t)
	zombie := f.tracked.leader
	zombie.Zombie = true
	f.probe.setRows([]ProcessIdentity{zombie})
	f.end(t)
	if err := f.wait(false); err != nil {
		t.Fatal(err)
	}
	reapWaitFor(t, func() bool { return f.probe.absentCalls.Load() >= 3 }, "single-PID absence was not checked")
	f.retained(t)
	f.noFinished(t)
}

func TestObservedReapJoiningStopsAbsenceWatch(t *testing.T) {
	f := newReapFixture(t, nil, true)
	f.cancel()
	reapAwait(t, f.tracked.done, "cancel did not stop observation")
	reapWaitFor(t, func() bool { return f.probe.absentCalls.Load() > 0 }, "absence watch did not start")
	go func() { _ = f.wait(true) }()
	reapWaitFor(t, func() bool {
		f.tracked.mu.Lock()
		defer f.tracked.mu.Unlock()
		return f.tracked.joining
	}, "WaitObserved did not start joining")
	before := f.probe.absentCalls.Load()
	window := time.NewTimer(2 * absenceWatchInterval)
	defer window.Stop()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-window.C:
			f.probe.setRows(nil)
			f.end(t)
			reapAwait(t, f.waitDone, "WaitObserved did not finish")
			return
		case <-poll.C:
			if got := f.probe.absentCalls.Load(); got != before {
				t.Fatalf("joining continued absence probes: before=%d after=%d", before, got)
			}
		}
	}
}

func TestObservedReapExplicitStopSkipsAbsenceProbe(t *testing.T) {
	probe := &reapProbe{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reapStop := make(chan struct{})
	tracked := &observedCommand{
		command: &exec.Cmd{}, probe: probe, pinnedLeader: true, reapStop: reapStop,
		stop: func() { cancel(); close(reapStop) },
	}
	observedCommands.Store(tracked.command, tracked)
	t.Cleanup(func() { observedCommands.CompareAndDelete(tracked.command, tracked) })
	// Explicit stop can precede the watch when observe is still shutting down.
	tracked.stop()
	if ctx.Err() == nil {
		t.Fatal("explicit stop did not cancel observation")
	}
	tracked.reclaimReapedLeaderAfterStop()
	if got := probe.absentCalls.Load(); got != 0 {
		t.Fatalf("explicitly stopped watch probed absence %d times", got)
	}
}

// Reclamation claims no drain, and a retained entry is still consumed by a
// later WaitObserved with its own fresh post-join census.
func TestObservedReapAbsenceRetainsFreshCensus(t *testing.T) {
	f := newReapFixture(t, nil, true)
	f.cancel()
	reapAwait(t, f.tracked.done, "cancel did not stop observation")
	f.end(t)
	if err := f.wait(false); err != nil {
		t.Fatal(err)
	}
	// The leader is not proven absent, so the entry stays.
	reapWaitFor(t, func() bool { return f.probe.absentCalls.Load() >= 3 }, "single-PID absence was not checked")
	f.retained(t)
	f.noFinished(t)
	f.probe.mu.Lock()
	before := len(f.probe.scopes)
	f.probe.mu.Unlock()
	// A later WaitObserved still owns final proof and must sample afresh.
	f.probe.setRows(nil)
	_ = WaitObserved(context.Background(), f.cmd)
	n, e := f.observer.result()
	if n != 1 || !e.Joined || !e.DrainKnown {
		t.Fatalf("later WaitObserved lost fresh evidence: calls=%d evidence=%+v", n, e)
	}
	f.probe.mu.Lock()
	defer f.probe.mu.Unlock()
	if len(f.probe.scopes) <= before {
		t.Fatalf("later WaitObserved skipped fresh census: scopes=%d before=%d", len(f.probe.scopes), before)
	}
}
func TestObservedReapFallback(t *testing.T) {
	f := newReapFixture(t, nil, false)
	f.end(t)
	if err := f.wait(false); err != nil {
		t.Fatal(err)
	}
	f.probe.setRows(nil)
	reapAwait(t, f.tracked.done, "fallback did not stop after complete absence")
	if _, ok := observedCommands.Load(f.cmd); ok {
		t.Fatal("fallback retained reaped command")
	}
	f.noFinished(t)
}
