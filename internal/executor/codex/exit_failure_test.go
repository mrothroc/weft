package codex

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// TestCodexNonzeroExitRetainsEngineFailure pins the diagnosability contract the
// streaming cliexec and pi recipes already meet: an in-process codex run that
// exits nonzero retains an EngineExitError so `weft run inspect` can show the
// engine failure instead of only a reason string.
func TestCodexNonzeroExitRetainsEngineFailure(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fail-codex")
	executortest.WriteFakeEngine(t, script, `#!/bin/sh
echo "fixture planning note"
echo "fixture codex diagnostic" >&2
exit 3
`)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}

	var exit *coreexecutor.EngineExitError
	if !errors.As(failed.Err, &exit) {
		t.Fatalf("FailedEvent.Err = %v, want *coreexecutor.EngineExitError", failed.Err)
	}
	if !strings.Contains(exit.Diagnostic.Message, "fixture codex diagnostic") {
		t.Errorf("Diagnostic.Message = %q, want the bounded stderr excerpt", exit.Diagnostic.Message)
	}
	if len(exit.Diagnostic.Message) > coreexecutor.FailureMessageLimit {
		t.Errorf("Diagnostic.Message has %d bytes, want at most %d", len(exit.Diagnostic.Message), coreexecutor.FailureMessageLimit)
	}
	if !strings.Contains(exit.Summary, "exit status 3") {
		t.Errorf("Summary = %q, want the exit code", exit.Summary)
	}
}
