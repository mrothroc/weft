//go:build darwin || linux

package executortest

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestReadinessTimeoutEarlyExit(t *testing.T) {
	var fired <-chan struct{}
	if !t.Run("exit-before-marker", func(t *testing.T) {
		ready, source := ReadinessTimeout(t)
		fired = source(0)
		binary := filepath.Join(t.TempDir(), "engine")
		WriteFakeEngine(t, binary, "#!/bin/sh\nexit 41\n"+ready)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := exec.CommandContext(ctx, binary).Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 41 {
			t.Fatalf("expected fake engine early exit 41, got %v", err)
		}
	}) {
		return
	}
	// Returning from Run also proves the unused watcher's cleanup joined.
	select {
	case <-fired:
		t.Fatal("an early exit triggered the readiness timeout")
	default:
	}
}

func TestReadinessTimeoutSignalsAfterWork(t *testing.T) {
	ready, source := ReadinessTimeout(t)
	binary := filepath.Join(t.TempDir(), "engine")
	WriteFakeEngine(t, binary, "#!/bin/sh\n"+ready)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	select {
	case <-source(0):
	case <-ctx.Done():
		t.Fatal("fake engine did not signal readiness")
	}
}
