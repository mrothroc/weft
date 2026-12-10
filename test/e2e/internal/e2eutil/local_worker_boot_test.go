package e2eutil

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestWaitForWorkerBootSnapshotsStderrWhileChildRuns drives the boot wait while
// a real child process is still running and writing to the captured stderr. The
// wait can only take its timeout path (the temp root has no runtime registry),
// so the stderr snapshot is taken exactly when the child is still writing --
// which is why the sink's Write and String must be synchronized. The sink is
// obtained through newWorkerStderr, the same constructor StartWorker uses, so a
// production regression (not a test-only one) is what this test detects.
func TestWaitForWorkerBootSnapshotsStderrWhileChildRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires /bin/sh")
	}

	stderr := newWorkerStderr()
	cmd := exec.Command("/bin/sh", "-c", "while :; do echo boot-line >&2; done")
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}

	exited, waitErr := reapInBackground(cmd)
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})

	// Let the child emit some stderr before the snapshot loop begins.
	time.Sleep(100 * time.Millisecond)

	for i := 0; i < 20; i++ {
		diag, err := waitForWorkerBoot(t.TempDir(), exited, waitErr, stderr, 80*time.Millisecond)
		if err == nil {
			t.Fatalf("waitForWorkerBoot unexpectedly succeeded")
		}
		if !strings.Contains(err.Error(), "timed out waiting for worker runtime registry entry") {
			t.Fatalf("waitForWorkerBoot error = %v, want timeout", err)
		}
		if diag == "" {
			t.Fatalf("iteration %d: diagnostic is empty; child stderr was lost", i)
		}
		if !strings.Contains(diag, "boot-line") {
			t.Fatalf("iteration %d: diagnostic %q does not contain child stderr", i, diag)
		}
	}
}

// TestWaitForWorkerBootEarlyExitLeavesExitObservable covers the other failure
// path: the child exits before it boots. The boot wait must report that exit
// with the child's stderr, and must not consume the exit signal, because the
// caller's cleanup waits on the same signal and would otherwise block forever.
func TestWaitForWorkerBootEarlyExitLeavesExitObservable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires /bin/sh")
	}

	stderr := newWorkerStderr()
	cmd := exec.Command("/bin/sh", "-c", "echo early-exit-line >&2; exit 3")
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	exited, waitErr := reapInBackground(cmd)

	diag, err := waitForWorkerBoot(t.TempDir(), exited, waitErr, stderr, 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "worker exited before startup") || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("waitForWorkerBoot error = %v, want early exit with exit status 3", err)
	}
	if !strings.Contains(diag, "early-exit-line") {
		t.Fatalf("diagnostic %q does not contain the child's stderr", diag)
	}

	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the exit signal was consumed by the boot wait; a cleanup waiting on it would block forever")
	}
}
