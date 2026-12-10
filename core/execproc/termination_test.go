package execproc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEngineTerminationGraceAndJoinAdmission(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "unused")
	cmd.Process = &os.Process{Pid: 42}
	fired := make(chan time.Time)
	armed := make(chan struct{})
	term := make(chan struct{})
	var expired, timerStopped atomic.Bool
	var mu sync.Mutex
	var phases []terminationPhase
	c := newTerminationController(cmd, func(phase terminationPhase) (bool, error) {
		mu.Lock()
		phases = append(phases, phase)
		mu.Unlock()
		if phase == terminationTerm {
			close(term)
		} else if !expired.Load() {
			t.Error("KILL preceded the grace boundary")
		}
		return true, nil
	})
	c.timer = func(d time.Duration) (<-chan time.Time, func()) {
		if d != EngineTerminationGrace {
			t.Errorf("grace=%v, want %v", d, EngineTerminationGrace)
		}
		close(armed)
		return fired, func() { timerStopped.Store(true) }
	}
	done := make(chan error, 1)
	go func() { _, err := c.stop(); done <- err }()
	<-term
	<-armed
	if allowed, wait := c.admitJoin(); allowed || wait == nil {
		t.Fatal("reaping admitted while group escalation was pending")
	}
	expired.Store(true)
	close(fired)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(phases) != 2 || phases[0] != terminationTerm || phases[1] != terminationKill {
		t.Fatalf("signals=%v, want TERM then KILL", phases)
	}
	if !timerStopped.Load() {
		t.Fatal("grace timer was not stopped/joined")
	}
	if allowed, _ := c.admitJoin(); !allowed {
		t.Fatal("join blocked after escalation")
	}
	if _, err := c.stop(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("stop after join admission=%v", err)
	}
}

func TestEngineTerminationConcurrentStopIsOneSequence(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "unused")
	cmd.Process = &os.Process{Pid: 42}
	fired := make(chan time.Time)
	armed := make(chan struct{})
	var signals atomic.Int32
	c := newTerminationController(cmd, func(terminationPhase) (bool, error) {
		signals.Add(1)
		return true, nil
	})
	c.timer = func(time.Duration) (<-chan time.Time, func()) {
		close(armed)
		return fired, func() {}
	}
	var callers sync.WaitGroup
	for range 8 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			if _, err := c.stop(); err != nil {
				t.Error(err)
			}
		}()
	}
	<-armed
	close(fired)
	callers.Wait()
	if signals.Load() != 2 {
		t.Fatalf("signals=%d, want one TERM/KILL sequence", signals.Load())
	}
}

func TestEngineTerminationSuccessfulJoinDoesNotArmGrace(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "unused")
	cmd.Process = &os.Process{Pid: 42}
	c := newTerminationController(cmd, func(terminationPhase) (bool, error) {
		t.Error("successful command received a stop signal")
		return true, nil
	})
	c.ready = func(int) (bool, error) { return true, nil }
	c.wait = func() error { return nil }
	c.timer = func(time.Duration) (<-chan time.Time, func()) {
		t.Error("successful command armed a grace timer")
		return nil, func() {}
	}
	if err := c.join(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEngineTerminationReadinessErrorCannotAuthorizeSignal(t *testing.T) {
	failure := errors.New("readiness unavailable")
	cmd := exec.CommandContext(t.Context(), "unused")
	cmd.Process = &os.Process{Pid: 42}
	c := newTerminationController(cmd, func(terminationPhase) (bool, error) {
		t.Error("readiness failure authorized a group signal")
		return true, nil
	})
	c.ready = func(int) (bool, error) { return false, failure }
	c.wait = func() error { return nil }
	err := c.join(t.Context())
	var observation *ProcessObservationError
	if !errors.Is(err, failure) || !errors.As(err, &observation) {
		t.Fatalf("readiness failure lost unknown evidence: %v", err)
	}
	if _, err := c.stop(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("late stop after failed readiness=%v", err)
	}
}

func TestImmediateTerminationDoesNotArmEngineGrace(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "unused")
	c := newTerminationController(cmd, nil)
	called := false
	c.immediate = func() (bool, error) { called = true; return true, nil }
	c.timer = func(time.Duration) (<-chan time.Time, func()) {
		t.Error("generic cancellation armed engine grace")
		return nil, func() {}
	}
	if owned, err := c.stop(); err != nil || !owned || !called {
		t.Fatalf("generic cancellation changed: owned=%v called=%v err=%v", owned, called, err)
	}
}

func TestEngineTerminationWaitObservedNotStarted(t *testing.T) {
	for _, failedStart := range []bool{false, true} {
		t.Run(map[bool]string{false: "never-started", true: "failed-start"}[failedStart], func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "/nonexistent/execproc-test-command")
			ConfigureCommand(cmd, EngineTermination)
			if failedStart {
				if err := cmd.Start(); err == nil {
					t.Fatal("missing command started")
				}
			}
			if err := WaitObserved(t.Context(), cmd); err == nil || err.Error() != "exec: not started" {
				t.Fatalf("WaitObserved=%v, want standard not-started error", err)
			}
			if _, ok := terminationCommands.Load(cmd); ok {
				t.Fatal("unstarted command retained termination controller")
			}
		})
	}
}

func TestEngineTerminationProofJoinDoesNotHoldAdmissionMutex(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "unused")
	cmd.Process = &os.Process{Pid: 42}
	cancelled, release := make(chan struct{}), make(chan struct{})
	var signals atomic.Int32
	c := newTerminationController(cmd, func(terminationPhase) (bool, error) {
		signals.Add(1)
		return true, nil
	})
	c.proof = func(ctx context.Context, _ *exec.Cmd) bool {
		<-ctx.Done()
		close(cancelled)
		<-release
		return false
	}
	c.timer = func(time.Duration) (<-chan time.Time, func()) {
		fired := make(chan time.Time)
		close(fired)
		return fired, func() {}
	}
	stopped := make(chan struct{})
	admitted := make(chan struct{})
	go func() { defer close(stopped); _, _ = c.stop() }()
	defer func() { close(release); <-stopped; <-admitted }()
	<-cancelled
	go func() {
		defer close(admitted)
		if allowed, done := c.admitJoin(); allowed || done != c.stopDone {
			t.Error("reaper admitted before census joined")
		}
	}()
	select {
	case <-admitted:
	case <-time.After(time.Second):
		t.Error("admission mutex held during census join")
	}
	if signals.Load() != 2 {
		t.Fatalf("signals=%d, want one TERM/KILL sequence", signals.Load())
	}
}
