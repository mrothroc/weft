//go:build linux

package procidentity

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

func TestLinuxLiveZombieProbe(t *testing.T) {
	checkLinuxLiveZombie(t, "Probe", Probe, true)
}

func TestLinuxLiveZombieCapture(t *testing.T) {
	checkLinuxLiveZombie(t, "Capture", func(pid int) (Identity, error) {
		return Capture(t.Context(), pid)
	}, false)
}

func checkLinuxLiveZombie(t *testing.T, name string, read func(int) (Identity, error), checkReaped bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	if testDeadline, ok := t.Deadline(); ok && testDeadline.Add(-time.Second).Before(deadline) {
		deadline = testDeadline.Add(-time.Second)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Wait()
		}
	})
	pid := cmd.Process.Pid
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		fields, err := linuxStatFields(pid)
		if err != nil {
			t.Fatal(err)
		}
		if fields[0] == "Z" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("pid %d did not become a zombie: %v", pid, ctx.Err())
		}
	}
	start, err := linuxStartTime(pid)
	if err != nil {
		t.Fatal(err)
	}
	_, err = read(pid)
	var state *ProcessStateError
	if !errors.Is(err, ErrProcessExited) || !errors.As(err, &state) || !state.Identity.StartedAt.Equal(start) {
		t.Errorf("%s zombie = %v, want Exited with start %v", name, err, start)
	}
	err = cmd.Wait()
	reaped = true
	if err != nil {
		t.Fatal(err)
	}
	if !checkReaped {
		return
	}
	for {
		_, err = Probe(pid)
		if errors.Is(err, ErrProcessGone) {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("Probe reaped pid %d = %v, want Gone", pid, err)
		}
	}
}
