package procidentity

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"wefthq.dev/weft/core/execproc"
)

func TestObservedCancellationDrainsExitedGroup(t *testing.T) {
	observer := &captureObserver{}
	ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), ExecutionProbe{})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", "exit 0")
	execproc.ConfigureCommand(cmd, execproc.EngineTermination)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatalf("StartObserved: %v", err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = execproc.WaitObserved(ctx, cmd)
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		// A non-reaping waitid uses the same readiness condition as the controller.
		var info [16]uint64
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, 1, uintptr(cmd.Process.Pid), uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOHANG|syscall.WNOWAIT, 0, 0)
		if errno != 0 && errno != syscall.EINTR {
			t.Fatalf("child exit readiness: %v", errno)
		}
		if errno == 0 && info[0] != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not become exit-ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	err := execproc.WaitObserved(ctx, cmd)
	var observation *execproc.ProcessObservationError
	if errors.As(err, &observation) {
		t.Fatalf("WaitObserved = %s: %v; joined=%t drain_known=%t reason=%q", observation.Reason, err, observer.finished.Joined, observer.finished.DrainKnown, observer.finished.Reason)
	}
	if (err != nil && !errors.Is(err, context.Canceled)) || !observer.finished.Joined || !observer.finished.DrainKnown {
		t.Fatalf("WaitObserved = %v; joined=%t drain_known=%t reason=%q", err, observer.finished.Joined, observer.finished.DrainKnown, observer.finished.Reason)
	}
	t.Logf("joined=%t drain_known=%t reason=%q", observer.finished.Joined, observer.finished.DrainKnown, observer.finished.Reason)
}
