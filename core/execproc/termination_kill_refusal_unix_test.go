//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// phasedProbe holds every census taken before the KILL until its proof is
// cancelled: the grace-period proof is simply too slow, as under gate load,
// and records no sticky sampling failure. Only a proof taken after the KILL
// can answer. afterKill counts the censuses that followed the KILL; sampled
// closes at the second, once the proof has evaluated a complete post-KILL
// sample and looped.
type phasedProbe struct {
	mu        sync.Mutex
	killed    bool
	rows      []ProcessIdentity
	afterKill int
	sampled   chan struct{}
	once      sync.Once
}

func (*phasedProbe) Capture(context.Context, int) (ProcessIdentity, error) {
	return ProcessIdentity{}, errors.New("unused capture")
}

func (p *phasedProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	p.mu.Lock()
	if !p.killed {
		p.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	defer p.mu.Unlock()
	p.afterKill++
	if p.afterKill == 2 {
		// The proof evaluated one complete post-KILL sample and looped.
		p.once.Do(func() { close(p.sampled) })
	}
	return append([]ProcessIdentity(nil), p.rows...), nil
}

func (*phasedProbe) SignalOwned(context.Context, ProcessIdentity) error {
	return errors.New("unused owned signal")
}

func (p *phasedProbe) markKilled() {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
}

type killRefusalFixture struct {
	cmd     *exec.Cmd
	probe   *phasedProbe
	phases  []string
	release func()
}

// startKillRefusalFixture starts a real leader in its own group and wires the
// engine termination controller to it. TERM is always a real group signal;
// killSignal decides the KILL. The TERM grace ends only once the leader is
// exit-ready, so the KILL meets a group whose leader is an unreaped zombie.
// The post-KILL proof bound ends only after that proof has evaluated a complete
// post-KILL census and sampled again, so expiry never cuts an evaluation short.
func startKillRefusalFixture(t *testing.T, killSignal func(int, syscall.Signal) error, extraRows func(leader int) []ProcessIdentity) *killRefusalFixture {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "read -r line; exit 0")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	f := &killRefusalFixture{cmd: cmd, probe: &phasedProbe{sampled: make(chan struct{})}}
	var mu sync.Mutex
	configureCommand(cmd, func(pid int, signal syscall.Signal) error {
		if signal == syscall.SIGKILL {
			f.probe.markKilled()
			err := killSignal(pid, signal)
			mu.Lock()
			f.phases = append(f.phases, "KILL="+errText(err))
			mu.Unlock()
			return err
		}
		err := syscall.Kill(pid, signal)
		mu.Lock()
		f.phases = append(f.phases, "TERM="+errText(err))
		mu.Unlock()
		return err
	}, EngineTermination)
	t.Cleanup(func() { terminationCommands.Delete(cmd) })
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leaderPID := cmd.Process.Pid
	leader := ProcessIdentity{PID: leaderPID, Group: leaderPID, Birth: "leader", Zombie: true}
	f.probe.rows = append([]ProcessIdentity{leader}, extraRows(leaderPID)...)
	observedCommands.Store(cmd, &observedCommand{probe: f.probe, leader: leader, pinnedLeader: true, owned: map[int]ProcessIdentity{leaderPID: leader}})
	t.Cleanup(func() { observedCommands.Delete(cmd) })
	value, _ := terminationCommands.Load(cmd)
	c := value.(*terminationController)
	var arms atomic.Int32
	c.timer = func(time.Duration) (<-chan time.Time, func()) {
		fired := make(chan time.Time)
		stop := make(chan struct{})
		first := arms.Add(1) == 1
		go func() {
			if first {
				deadline := time.Now().Add(10 * time.Second)
				for {
					if ready, err := childExitReady(leaderPID); err == nil && ready || time.Now().After(deadline) {
						break
					}
					time.Sleep(time.Millisecond)
				}
			} else {
				select {
				case <-f.probe.sampled:
				case <-stop:
					return
				}
			}
			select {
			case fired <- time.Now():
			case <-stop:
			}
		}()
		var once sync.Once
		return fired, func() { once.Do(func() { close(stop) }) }
	}
	f.release = func() { _ = stdin.Close(); _ = cmd.Wait() }
	t.Cleanup(f.release)
	return f
}

func errText(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}

// A SIGKILL refused because the pinned group is zombie-only (Darwin answers
// kill(-pgid) with EPERM when no member can be signalled) is discharged by a
// quiescence proof taken after the KILL, exactly as a refused TERM is by the
// grace-period proof. A failed census during the grace keeps the first proof
// from discharging anything.
func TestEngineTerminationKillRefusalOnZombieOnlyGroupIsProvenQuiet(t *testing.T) {
	f := startKillRefusalFixture(t, syscall.Kill, func(int) []ProcessIdentity { return nil })
	value, _ := terminationCommands.Load(f.cmd)
	owned, err := value.(*terminationController).stop()
	f.probe.mu.Lock()
	afterKill := f.probe.afterKill
	f.probe.mu.Unlock()
	t.Logf("phases=%v owned=%t err=%v post-KILL censuses=%d", f.phases, owned, err, afterKill)
	if runtime.GOOS == "darwin" && (len(f.phases) != 2 || f.phases[1] != "KILL="+syscall.EPERM.Error()) {
		t.Fatalf("fixture did not reach a zombie-only KILL refusal: %v", f.phases)
	}
	if !owned || err != nil {
		t.Fatalf("proven-quiet KILL refusal stayed hard: owned=%t err=%v", owned, err)
	}
	if runtime.GOOS == "darwin" && afterKill == 0 {
		t.Fatal("KILL refusal discharged without a post-KILL census")
	}
}

// Negative control: a live member of the pinned group keeps the refused KILL
// hard, even though the leader itself is exit-ready.
func TestEngineTerminationKillRefusalWithLiveGroupMemberStaysHard(t *testing.T) {
	member := exec.Command("sleep", "30")
	f := startKillRefusalFixture(t, func(int, syscall.Signal) error { return syscall.EPERM }, func(leader int) []ProcessIdentity {
		member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leader}
		if err := member.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = member.Process.Kill(); _ = member.Wait() })
		return []ProcessIdentity{{PID: member.Process.Pid, Group: leader, Birth: "member"}}
	})
	value, _ := terminationCommands.Load(f.cmd)
	owned, err := value.(*terminationController).stop()
	f.probe.mu.Lock()
	afterKill := f.probe.afterKill
	f.probe.mu.Unlock()
	t.Logf("phases=%v owned=%t err=%v post-KILL censuses=%d", f.phases, owned, err, afterKill)
	var refusal *startedGroupSignalRefusedError
	if !owned || !errors.As(err, &refusal) || refusal.phase != "SIGKILL" || !errors.Is(refusal, syscall.EPERM) {
		t.Fatalf("live member lost the hard SIGKILL refusal: owned=%t err=%v", owned, err)
	}
	if afterKill == 0 {
		t.Fatal("post-KILL proof never sampled the live member")
	}
}
