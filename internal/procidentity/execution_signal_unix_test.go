//go:build darwin || linux

package procidentity

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestExecutionSignalOwnedChild(t *testing.T) {
	s := executionSignaller(t)
	cmd := exec.Command("/bin/sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	id, err := (ExecutionProbe{}).Capture(t.Context(), cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	wrong := id
	wrong.Birth = "replacement-birth"
	if err := s.SignalOwned(t.Context(), wrong); err == nil {
		t.Fatal("birth mismatch allowed destructive signal")
	}
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("birth mismatch killed owned child:", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.SignalOwned(ctx, id); err == nil {
		t.Fatal("cancelled context allowed signal")
	}
	if err := s.SignalOwned(t.Context(), id); errors.Is(err, ErrUnsupported) {
		if alive := cmd.Process.Signal(syscall.Signal(0)); alive != nil {
			t.Fatal("unsupported signal killed child:", alive)
		}
		t.Skip("native identity signalling unavailable on this platform")
	} else if err != nil {
		t.Fatal("identity-bound signal unavailable:", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		status := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Fatalf("unexpected child exit: %v", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("identity-signalled child did not join")
	}
}
