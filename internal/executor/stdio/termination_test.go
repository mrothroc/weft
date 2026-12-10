//go:build darwin || linux

package stdio

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestStdioTerminationJoinsBeforeClosingCancelledStream(t *testing.T) {
	ready, source := stdioTerminationReadiness(t)
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\ntrap '' TERM\n"+ready)
	parent := coreexecutor.WithAttemptDrain(t.Context())
	ctx, release := coreexecutor.ExecutionAttemptContext(execproc.WithTimeoutSource(parent, source), time.Hour)
	defer release()
	ctx = execproc.WithProcessEvidenceCollector(ctx, coreexecutor.AttemptDrainFromContext(parent))
	events, err := NewStdioExecutor(binary).Execute(ctx, t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		for range events {
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(execproc.EngineTerminationGrace + 3*time.Second):
		t.Error("stdio stream did not join killed process")
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("stdio cleanup failed")
		}
	}
	if coreexecutor.AttemptDrainFromContext(parent).Unknown() {
		t.Fatal("stream closed without final positive census")
	}
}

func stdioTerminationReadiness(t *testing.T) (string, func(time.Duration) <-chan struct{}) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ready")
	done := make(chan struct{})
	fired := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if _, err := os.Stat(path); err == nil {
					close(fired)
					return
				}
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
	return fmt.Sprintf("printf ready > %q\nwhile :; do sleep 1; done\n", path), func(time.Duration) <-chan struct{} { return fired }
}
