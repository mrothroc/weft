//go:build darwin || linux

package procidentity

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The real kernel answers: an unreaped child settles as exited, a reaped one as
// gone, and a live one is never settled.
func TestSettleExitReadsTheKernelForARealChild(t *testing.T) {
	table := IndependentTable{OperatorUID: int64(os.Geteuid()), deadline: time.Now().Add(10 * time.Second)}
	cmd := exec.Command("/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	row := NativeProcess{UID: table.OperatorUID}
	row.Process.PID = cmd.Process.Pid
	if err := table.SettleExit(t.Context(), row); err == nil || errors.Is(err, ErrProcessGone) || errors.Is(err, ErrProcessExited) {
		t.Fatalf("a live child settled as finished: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	// The signal is delivered asynchronously: wait until the kernel shows the
	// child leaving before asking for the settlement.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := Probe(cmd.Process.Pid); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the killed child still reads as live")
		}
	}
	// Unreaped: the wait must end at exited, never at gone.
	if err := table.SettleExit(t.Context(), row); !errors.Is(err, ErrProcessExited) || errors.Is(err, ErrProcessGone) {
		t.Fatalf("a killed, unreaped child settled as %v", err)
	}
	_ = cmd.Wait()
	reaped = true
	if err := table.SettleExit(t.Context(), row); !errors.Is(err, ErrProcessGone) {
		t.Fatalf("a reaped child settled as %v", err)
	}
}
