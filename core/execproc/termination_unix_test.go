//go:build darwin || linux

package execproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEngineTerminationChild(t *testing.T) {
	mode := os.Getenv("WEFT_TERMINATION_CHILD")
	if mode == "" {
		return
	}
	if mode == "exit" {
		fmt.Println("ready")
		os.Exit(0)
	}
	if mode == "ignore" {
		time.AfterFunc(45*time.Second, func() { os.Exit(2) }) // failure-only fixture safety valve
		signal.Ignore(syscall.SIGTERM)
		if path := os.Getenv("WEFT_TERMINATION_READY_FILE"); path != "" {
			if err := os.WriteFile(path, []byte("ready"), 0600); err != nil { // #nosec G703 -- self-test fixture path supplied by the parent from t.TempDir.
				os.Exit(2)
			}
		}
		fmt.Println("ready")
		for {
			time.Sleep(time.Hour)
		}
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	if mode == "leader" {
		path := os.Getenv("WEFT_TERMINATION_READY_FILE")
		executable, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		child := exec.Command(executable, "-test.run=^TestEngineTerminationChild$")
		child.Env = append(os.Environ(), "WEFT_TERMINATION_CHILD=ignore")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			if _, err := os.Stat(path); err == nil { // #nosec G703 -- self-test fixture path supplied by the parent from t.TempDir.
				break
			}
			if time.Now().After(deadline) {
				os.Exit(2)
			}
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Printf("descendant:%d\n", child.Process.Pid)
	}
	fmt.Println("ready")
	<-term
	fmt.Println("term-cooperated")
	os.Exit(0)
}

func TestEngineTerminationNativeProcessGroup(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("exit", func(t *testing.T) {
		result := Run(t.Context(), Spec{Binary: executable, Args: []string{"-test.run=^TestEngineTerminationChild$"}, Env: []string{"WEFT_TERMINATION_CHILD=exit"}, TerminationPolicy: EngineTermination})
		if result.Class != Success {
			t.Fatalf("successful child changed: %+v", result)
		}
	})
	for _, mode := range []string{"cooperate", "ignore", "leader"} {
		t.Run(mode, func(t *testing.T) {
			ready := &signalOnNewline{ch: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestEngineTerminationChild$")
			ConfigureCommand(cmd, EngineTermination)
			// Keep the direct-child backstop beyond the watchdog: only the shared
			// KILL can satisfy this test, including the disable-KILL mutation.
			cmd.WaitDelay = 30 * time.Second
			cmd.Env = append(os.Environ(), "WEFT_TERMINATION_CHILD="+mode, "WEFT_TERMINATION_READY_FILE="+filepath.Join(t.TempDir(), "ready"))
			var output bytes.Buffer
			cmd.Stdout = io.MultiWriter(&output, ready)
			if err := StartObserved(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			value, _ := terminationCommands.Load(cmd)
			controller := value.(*terminationController)
			done := make(chan error, 1)
			joined := make(chan struct{})
			go func() { done <- WaitObserved(ctx, cmd); close(joined) }()
			t.Cleanup(func() {
				cancel()
				select {
				case <-joined:
					return
				default:
				}
				// The controller's admission lock proves the original child is unreaped.
				// Never signal a group after the reaper has been admitted.
				controller.mu.Lock()
				if !controller.joining {
					_, _ = signalStartedGroupPhase(cmd, syscall.SIGKILL, syscall.Kill)
				}
				controller.mu.Unlock()
				select {
				case <-joined:
				case <-time.After(10 * time.Second):
					t.Error("fixture cleanup did not join")
				}
			})
			select {
			case <-ready.ch:
			case <-time.After(20 * time.Second):
				t.Fatal("fixture never announced readiness")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Fatal("engine termination did not release join/pipes")
			}
			text := output.String()
			if (mode == "cooperate" || mode == "leader") && !strings.Contains(text, "term-cooperated") {
				t.Fatal("TERM-cooperative child was killed without its grace")
			}
			if mode == "ignore" && (!cmd.ProcessState.Sys().(syscall.WaitStatus).Signaled() || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL) {
				t.Fatalf("resistant child did not receive KILL: %v", cmd.ProcessState)
			}
			if mode == "leader" {
				for _, line := range strings.Split(text, "\n") {
					if value, ok := strings.CutPrefix(line, "descendant:"); ok {
						pid, err := strconv.Atoi(value)
						if err != nil {
							t.Fatal(err)
						}
						waitForProcessGone(t, pid, 10*time.Second)
						return
					}
				}
				t.Fatal("descendant identity missing")
			}
		})
	}
}

func TestEngineTerminationReadinessPinsExitedChild(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd, EngineTermination)
	if err := StartObserved(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = WaitObserved(context.Background(), cmd) })
	waitEngineChildExitReady(t, cmd.Process.Pid)
	// Repeating waitid must still find the unreaped child.
	if ready, err := childExitReady(cmd.Process.Pid); err != nil || !ready {
		t.Fatalf("readiness reaped the child: ready=%v err=%v", ready, err)
	}
	if err := WaitObserved(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
}

func waitEngineChildExitReady(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ready, err := childExitReady(pid)
		if err != nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("child exit readiness unavailable")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestEngineTerminationRefusalWithLiveGroupMember(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "read -r line; exit 0")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }() // Best-effort fixture cleanup; the child may already have exited.
	configureCommand(cmd, func(int, syscall.Signal) error { return syscall.EPERM }, EngineTermination)
	defer terminationCommands.Delete(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	leaderPID := cmd.Process.Pid
	member := exec.Command("sleep", "30")
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leaderPID}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = member.Process.Kill(); _ = member.Wait() }()
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	waitEngineChildExitReady(t, leaderPID)
	if group, err := syscall.Getpgid(member.Process.Pid); err != nil || group != leaderPID {
		t.Fatalf("live member group=%d, want %d: %v", group, leaderPID, err)
	}

	leader := ProcessIdentity{PID: leaderPID, Group: leaderPID, Birth: "leader", Zombie: true}
	probe := &descendantProbe{rows: []ProcessIdentity{leader, {PID: member.Process.Pid, Group: leaderPID, Birth: "member"}}}
	observedCommands.Store(cmd, &observedCommand{probe: probe, leader: leader, pinnedLeader: true, owned: map[int]ProcessIdentity{leaderPID: leader}})
	defer observedCommands.Delete(cmd)
	value, _ := terminationCommands.Load(cmd)
	owned, err := value.(*terminationController).stop()
	var refusal *startedGroupSignalRefusedError
	if !owned || !errors.As(err, &refusal) || !errors.Is(refusal, syscall.EPERM) {
		t.Fatalf("live member lost hard refusal: owned=%t err=%v (want SIGTERM EPERM)", owned, err)
	}
	if refusal.phase != "SIGTERM" {
		t.Fatalf("live member lost hard SIGTERM refusal: retained %s refusal: %v", refusal.phase, refusal)
	}
	probe.mu.Lock()
	censuses := probe.censuses
	probe.mu.Unlock()
	if censuses == 0 {
		t.Fatal("quiescence proof did not sample the live member")
	}
	t.Logf("live member kept %s refusal hard: %v", refusal.phase, refusal)
}

func TestEngineTerminationSignalRefusalRetainsPhase(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "unused")
	cmd.Process = &os.Process{Pid: 42}
	ConfigureCommand(cmd, EngineTermination)
	t.Cleanup(func() { terminationCommands.Delete(cmd) })
	owned, err := signalStartedGroupPhase(cmd, syscall.SIGTERM, func(int, syscall.Signal) error { return syscall.EPERM })
	var refused *startedGroupSignalRefusedError
	var phased interface{ SignalPhase() string }
	if !errors.As(err, &phased) || phased.SignalPhase() != "SIGTERM" {
		t.Fatalf("signal phase unavailable: %v", err)
	}
	if !owned || !errors.As(err, &refused) || !errors.Is(err, syscall.EPERM) || refused.phase != "SIGTERM" {
		t.Fatalf("TERM refusal lost phase/type: owned=%v err=%v", owned, err)
	}
}

func TestImmediateTerminationCancelBeforeAndAfterReap(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/sleep", "30")
	type groupSignal struct {
		pid    int
		signal syscall.Signal
	}
	var sends []groupSignal
	allowSend := true
	configureCommand(cmd, func(pid int, signal syscall.Signal) error {
		sends = append(sends, groupSignal{pid, signal})
		// After Wait the group ID may be reused. Record attempts without forwarding them.
		if !allowSend {
			return nil
		}
		if pid != -cmd.Process.Pid || signal != syscall.SIGKILL {
			t.Fatalf("unexpected group signal: pid=%d signal=%v", pid, signal)
		}
		return syscall.Kill(pid, signal)
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pgid := cmd.Process.Pid
	// Make the second group member our child too, so we can reap both ourselves.
	member := exec.Command("/bin/sleep", "30")
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = member.Process.Kill(); _ = member.Wait() })

	if err := cmd.Cancel(); err != nil {
		t.Fatalf("Cancel before Wait: %v", err)
	}
	if len(sends) == 0 {
		t.Fatal("Cancel before Wait sent no group signal")
	}
	for _, child := range []*exec.Cmd{cmd, member} {
		var exit *exec.ExitError
		if err := child.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("Wait for PID %d = %v, want SIGKILL", child.Process.Pid, err)
		}
	}
	if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group %d still present after Wait: %v", pgid, err)
	}

	allowSend = false
	before := len(sends)
	if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("Cancel after Wait = %v, want os.ErrProcessDone", err)
	}
	if len(sends) != before {
		t.Errorf("Cancel after Wait attempted group signals: %v", sends[before:])
	}
}

func TestImmediateTerminationFallsBackWithoutOwnedGroup(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "read -r line")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()

	sends := 0
	configureCommand(cmd, func(int, syscall.Signal) error {
		sends++
		return nil
	})
	cmd.SysProcAttr.Setpgid = false
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	cancelErr := cmd.Cancel()
	// Let the child exit on EOF if cancellation failed to kill it.
	_ = stdin.Close()
	if cancelErr != nil || sends != 0 {
		t.Fatalf("Cancel = %v with %d group sends, want nil and zero sends", cancelErr, sends)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("Wait after fallback = %v, want SIGKILL", err)
	}
}

func TestImmediateTerminationPreservesMissingGroupFallback(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/sleep", "30")
	sends := 0
	configureCommand(cmd, func(pid int, signal syscall.Signal) error {
		sends++
		if pid != -cmd.Process.Pid || signal != syscall.SIGKILL {
			t.Fatalf("unexpected group signal: pid=%d signal=%v", pid, signal)
		}
		return syscall.ESRCH
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if err := cmd.Cancel(); err != nil || sends != 1 {
		t.Fatalf("missing-group cancellation = %v with %d group sends, want successful fallback after one send", err, sends)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("Wait after fallback = %v, want SIGKILL", err)
	}
}
