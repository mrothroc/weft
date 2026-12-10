package execproc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// TerminationPolicy selects cancellation without changing the command's timeout.
type TerminationPolicy uint8

const (
	// ImmediateTermination preserves the default group-kill behavior.
	ImmediateTermination TerminationPolicy = iota
	// EngineTermination allows the owned group to cooperate before escalation.
	// StartObserved and WaitObserved must own this command's launch and join.
	EngineTermination

	// EngineTerminationGrace is independent of the inherited-pipe backstop.
	EngineTerminationGrace = time.Second
)

type terminationPhase uint8

const (
	terminationTerm terminationPhase = iota
	terminationKill
)

// Only opted-in commands enter this map. Launch failure and owned join remove it.
var terminationCommands sync.Map

type terminationController struct {
	cmd    *exec.Cmd
	signal func(terminationPhase) (bool, error)
	ready  func(int) (bool, error)
	proof  func(context.Context, *exec.Cmd) bool
	wait   func() error
	timer  func(time.Duration) (<-chan time.Time, func())

	immediate    func() (bool, error)
	mu           sync.Mutex
	stopping     bool
	stopped      bool
	joining      bool
	finished     bool
	owned        bool
	stopDone     chan struct{}
	joinDone     chan struct{}
	stopErr      error
	lifecycleErr error
	result       error
}

func newTerminationController(cmd *exec.Cmd, signal func(terminationPhase) (bool, error), launch ...context.Context) *terminationController {
	timer := func(d time.Duration) (<-chan time.Time, func()) {
		timer := time.NewTimer(d)
		return timer.C, func() { timer.Stop() }
	}
	if len(launch) != 0 {
		if source := TimeoutSourceFromContext(launch[0], "term-grace"); source != nil {
			timer = func(d time.Duration) (<-chan time.Time, func()) {
				fired := source(d)
				elapsed, stop, done := make(chan time.Time), make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					select {
					case <-fired:
						close(elapsed)
					case <-stop:
					}
				}()
				return elapsed, func() { close(stop); <-done }
			}
		}
	}
	return &terminationController{cmd: cmd, signal: signal, ready: childExitReady, wait: cmd.Wait, proof: originalGroupQuiescent,
		stopDone: make(chan struct{}), joinDone: make(chan struct{}),
		timer: timer}
}

func engineTerminationRequested(policies []TerminationPolicy) bool {
	if len(policies) > 1 || len(policies) == 1 && policies[0] != ImmediateTermination && policies[0] != EngineTermination {
		panic("execproc: invalid termination policy")
	}
	return len(policies) == 1 && policies[0] == EngineTermination
}

func registerEngineTermination(ctx context.Context, cmd *exec.Cmd, signal func(terminationPhase) (bool, error)) {
	controller := newTerminationController(cmd, signal, ctx)
	terminationCommands.Store(cmd, controller)
	cmd.Cancel = func() error { _, err := controller.stop(); return err }
}

func registerImmediateTermination(cmd *exec.Cmd, cancel func() (bool, error)) {
	controller := newTerminationController(cmd, nil)
	controller.immediate = cancel
	cmd.Cancel = func() error { _, err := controller.stop(); return err }
}

func prepareTermination(cmd *exec.Cmd) error {
	if _, ok := terminationCommands.Load(cmd); !ok {
		return nil
	}
	if !engineTerminationSupported() {
		return errors.New("engine termination requires non-reaping child readiness on this platform")
	}
	if cmd.WaitDelay <= EngineTerminationGrace {
		cmd.WaitDelay = CLIWaitDelay
	}
	return nil
}

func terminationErrors(a, b error) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return errors.Join(a, b)
}

// stop never signals after join admission. The unreaped child pins its original
// group while TERM, the grace, and KILL execute, even if the leader exits early.
func (c *terminationController) stop() (bool, error) {
	c.mu.Lock()
	if c.immediate != nil {
		defer c.mu.Unlock()
		return c.immediate()
	}
	if c.joining {
		c.mu.Unlock()
		return false, os.ErrProcessDone
	}
	if c.cmd.Process == nil || c.cmd.Process.Pid <= 1 {
		c.mu.Unlock()
		return false, nil
	}
	if c.stopping {
		done := c.stopDone
		c.mu.Unlock()
		<-done
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.owned, c.stopErr
	}
	c.stopping = true
	owned, termErr := c.signal(terminationTerm)
	c.mu.Unlock()

	// A completed fresh census can avoid signalling an already quiescent
	// original group. Readiness alone never authorizes skipping escalation.
	proofCtx, cancelProof := context.WithCancel(context.Background())
	proofDone := make(chan struct{})
	var quiescent atomic.Bool
	go func() { defer close(proofDone); quiescent.Store(c.proof(proofCtx, c.cmd)) }()
	grace, stopTimer := c.timer(EngineTerminationGrace)
	<-grace
	stopTimer()

	c.mu.Lock()
	var killOwned bool
	var killErr error
	quiet := quiescent.Load()
	// A zombie-only group can refuse a signal. Only the quiescence proof
	// for this pinned group can discharge that refusal before join.
	if refused, ok := termErr.(*startedGroupSignalRefusedError); quiet && ok && refused.group == c.cmd.Process.Pid {
		termErr = nil
	}
	if termErr != nil || !quiet {
		killOwned, killErr = c.signal(terminationKill)
	}
	c.mu.Unlock()
	// Signalling is complete, but stopping remains unpublished until the proof
	// goroutine joins. admitJoin still returns stopDone, and concurrent stops
	// wait on that same fence. Thus no reaper can recycle the pinned group
	// during this unlocked wait, and only this caller publishes completion.
	cancelProof()
	<-proofDone
	// A KILL can meet a group the TERM already left zombie-only, and Darwin
	// refuses kill(-pgid) with EPERM when no member can be signalled. As for
	// TERM, only a quiescence proof of this pinned group can discharge that
	// refusal, and it must be taken after the KILL. Join admission is still
	// fenced, so the unreaped leader keeps pinning the group during the proof.
	if refused, ok := killErr.(*startedGroupSignalRefusedError); ok && refused.group == c.cmd.Process.Pid && c.quiescentAfterKill() {
		killErr = nil
	}
	c.mu.Lock()
	c.owned, c.stopErr = owned || killOwned, terminationErrors(termErr, killErr)
	c.stopped = true
	close(c.stopDone)
	c.mu.Unlock()
	return owned || killOwned, terminationErrors(termErr, killErr)
}

// quiescentAfterKill runs one fresh quiescence proof of the pinned group,
// bounded by a grace interval. Expiry cancels the proof, which then reports
// false unless it had already proven quiescence.
func (c *terminationController) quiescentAfterKill() bool {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan bool, 1)
	go func() { result <- c.proof(ctx, c.cmd) }()
	bound, stopBound := c.timer(EngineTerminationGrace)
	defer stopBound()
	select {
	case quiet := <-result:
		return quiet
	case <-bound:
		cancel()
		return <-result
	}
}

// admitJoin serializes the one reaper against every possible group signal.
func (c *terminationController) admitJoin() (bool, <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping && !c.stopped {
		return false, c.stopDone
	}
	if c.joining {
		return false, c.joinDone
	}
	c.joining = true
	return true, nil
}

func (c *terminationController) join(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		c.mu.Lock()
		if c.finished {
			result := c.result
			c.mu.Unlock()
			return result
		}
		if c.joining {
			done := c.joinDone
			c.mu.Unlock()
			<-done
			continue
		}
		c.mu.Unlock()
		if ctx.Err() != nil {
			_, _ = c.stop()
		}
		// An unstarted command has no PID to poll. Still admit the sole wait
		// owner below so cmd.Wait supplies its standard not-started error.
		ready := c.cmd.Process == nil
		var err error
		if !ready {
			ready, err = c.ready(c.cmd.Process.Pid)
		}
		if err != nil {
			// Do not authorize a late signal against an unverified lifecycle.
			c.mu.Lock()
			c.lifecycleErr = err
			c.mu.Unlock()
		}
		if !ready && err == nil {
			if ctx.Err() != nil {
				// A completed stop may still leave a kernel-blocked child.
				// Do not spin on an already-closed cancellation channel.
				<-poll.C
			} else {
				select {
				case <-ctx.Done():
				case <-poll.C:
				}
			}
			continue
		}
		if allowed, done := c.admitJoin(); !allowed {
			<-done
			continue
		}
		waitErr := c.wait()
		c.mu.Lock()
		terminationErr := terminationErrors(c.stopErr, c.lifecycleErr)
		if terminationErr != nil {
			waitErr = errors.Join(waitErr, &ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: terminationErr})
		}
		c.result, c.finished = waitErr, true
		close(c.joinDone)
		c.mu.Unlock()
		return waitErr
	}
}

func waitConfiguredCommand(ctx context.Context, cmd *exec.Cmd) error {
	if value, ok := terminationCommands.Load(cmd); ok {
		defer terminationCommands.Delete(cmd)
		return value.(*terminationController).join(ctx)
	}
	return cmd.Wait()
}
