package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestClaudeCodeExecutor_Complete(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
echo "All tests pass. Implementation complete."
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t1", Title: "Test task"},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	hasComplete := false
	for ev := range events {
		if ce, ok := ev.(executor.CompleteEvent); ok {
			hasComplete = true
			if ce.TaskID != "t1" {
				t.Errorf("task_id = %q, want %q", ce.TaskID, "t1")
			}
		}
	}
	if !hasComplete {
		t.Error("expected CompleteEvent")
	}
}

func TestClaudeCodeExecutor_Failed(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
echo "Error: compilation failed" >&2
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t2", Title: "Failing task"},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	hasFailed := false
	for ev := range events {
		if _, ok := ev.(executor.FailedEvent); ok {
			hasFailed = true
		}
	}
	if !hasFailed {
		t.Error("expected FailedEvent")
	}
}

func TestClaudeCodeExecutor_ChannelClosed(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
echo "Done."
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t3", Title: "Channel test"},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	count := 0
	for range events {
		count++
	}
	if count == 0 {
		t.Error("expected at least one event")
	}
	// Channel should be closed now — this should not block.
}

func TestClaudeCodeExecutor_ContextCancellation(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "mock-claude")
	content := `#!/bin/sh
sleep 30
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: 0})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t4", Title: "Cancel test"},
	}

	events, err := exec.Execute(ctx, "", quest)
	if err != nil {
		// Error from cancelled context is acceptable.
		return
	}

	// Drain events — should not hang.
	for range events {
	}
}

func TestClaudeCodeExecutor_NonZeroExitFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	script := writeClaudeScript(t, `echo "All tests pass. Implementation complete."
echo "stderr fallback marker" >&2
exit 2
`)

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "nonzero-fallback", Title: "Non-zero fallback"},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var hasComplete bool
	var fallback *executor.FailedEvent
	for _, ev := range drainClaudeEvents(t, events) {
		switch e := ev.(type) {
		case executor.CompleteEvent:
			hasComplete = true
			if e.TaskID != "nonzero-fallback" {
				t.Fatalf("complete task id = %q, want nonzero-fallback", e.TaskID)
			}
		case executor.FailedEvent:
			failed := e
			fallback = &failed
		}
	}

	if !hasComplete {
		t.Fatal("expected CompleteEvent from stdout parsing")
	}
	if fallback == nil {
		t.Fatal("expected appended FailedEvent fallback")
	}
	if fallback.TaskID != "nonzero-fallback" {
		t.Fatalf("failed task id = %q, want nonzero-fallback", fallback.TaskID)
	}
	if !strings.Contains(fallback.Reason, "exited with code 2") {
		t.Fatalf("fallback reason = %q, want exit code", fallback.Reason)
	}
}

func TestClaudeCodeExecutor_MultiEventTaskIDAssignment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	script := writeClaudeScript(t, `echo "Step 1 of 4"
echo "I need clarification on the schema"
`)

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "multi-event-task", Title: "Multi event"},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var hasProgress bool
	var hasEscalate bool
	for _, ev := range drainClaudeEvents(t, events) {
		switch e := ev.(type) {
		case executor.ProgressEvent:
			hasProgress = true
			if e.TaskID != "multi-event-task" {
				t.Fatalf("progress task id = %q, want multi-event-task", e.TaskID)
			}
		case executor.EscalateEvent:
			hasEscalate = true
			if e.TaskID != "multi-event-task" {
				t.Fatalf("escalate task id = %q, want multi-event-task", e.TaskID)
			}
		case executor.CompleteEvent:
			if e.TaskID != "multi-event-task" {
				t.Fatalf("complete task id = %q, want multi-event-task", e.TaskID)
			}
		case executor.FailedEvent:
			if e.TaskID != "multi-event-task" {
				t.Fatalf("failed task id = %q, want multi-event-task", e.TaskID)
			}
		}
	}

	if !hasProgress {
		t.Fatal("expected ProgressEvent")
	}
	if !hasEscalate {
		t.Fatal("expected EscalateEvent")
	}
}

func TestClaudeCodeExecutor_WaitDelayBoundsGrandchildPipeHold(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	script := writeClaudeScript(t, `sleep 30 &
echo "Implementation complete."
exit 0
`)

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "waitdelay-task", Title: "WaitDelay"},
	}

	start := time.Now()
	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var hasComplete bool
	for _, ev := range drainClaudeEvents(t, events) {
		if ce, ok := ev.(executor.CompleteEvent); ok {
			hasComplete = true
			if ce.TaskID != "waitdelay-task" {
				t.Fatalf("complete task id = %q, want waitdelay-task", ce.TaskID)
			}
		}
	}
	elapsed := time.Since(start)

	if !hasComplete {
		t.Fatal("expected CompleteEvent")
	}
	if elapsed >= 20*time.Second {
		t.Fatalf("elapsed = %v, want < 20s", elapsed)
	}
}

func TestClaudeCodeExecutor_TimeoutEmitsFailedEvent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	script := writeClaudeScript(t, `sleep 30
`)

	exec := NewClaudeCodeExecutor(Config{BinaryPath: script, Timeout: 300 * time.Millisecond})
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "timeout-task", Title: "Timeout"},
	}

	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	got := drainClaudeEvents(t, events)
	if len(got) != 1 {
		t.Fatalf("events len = %d, want 1: %+v", len(got), got)
	}
	failed, ok := got[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event = %T %+v, want FailedEvent", got[0], got[0])
	}
	if failed.TaskID != "timeout-task" {
		t.Fatalf("task id = %q, want timeout-task", failed.TaskID)
	}
	if !strings.Contains(failed.Reason, "timed out") {
		t.Fatalf("reason = %q, want timeout text", failed.Reason)
	}
}

// Compile-time interface check.
var _ executor.Executor = (*ClaudeCodeExecutor)(nil)
