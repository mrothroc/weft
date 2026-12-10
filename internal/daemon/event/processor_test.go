package event

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
)

// mockTaskUpdater records calls made to TaskUpdater methods.
type mockTaskUpdater struct {
	mu    sync.Mutex
	calls []mockCall
}

type mockCall struct {
	method string
	args   map[string]any
}

func (m *mockTaskUpdater) record(method string, args map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, mockCall{method: method, args: args})
}

func (m *mockTaskUpdater) getCalls() []mockCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]mockCall, len(m.calls))
	copy(result, m.calls)
	return result
}

func (m *mockTaskUpdater) LogProgress(ctx context.Context, taskID string, percentage int, notes string) error {
	m.record("LogProgress", map[string]any{"taskID": taskID, "percentage": percentage, "notes": notes})
	return nil
}

func (m *mockTaskUpdater) CompleteTask(ctx context.Context, taskID string, summary string) error {
	m.record("CompleteTask", map[string]any{"taskID": taskID, "summary": summary})
	return nil
}

func (m *mockTaskUpdater) FailTask(ctx context.Context, taskID string, reason string) error {
	m.record("FailTask", map[string]any{"taskID": taskID, "reason": reason})
	return nil
}

func (m *mockTaskUpdater) PauseTask(ctx context.Context, taskID string) error {
	m.record("PauseTask", map[string]any{"taskID": taskID})
	return nil
}

// mockSessionTracker records session lifecycle calls.
type mockSessionTracker struct {
	mu    sync.Mutex
	calls []mockCall
}

func (m *mockSessionTracker) record(method string, args map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, mockCall{method: method, args: args})
}

func (m *mockSessionTracker) getCalls() []mockCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]mockCall, len(m.calls))
	copy(result, m.calls)
	return result
}

func (m *mockSessionTracker) UpdateProgress(ctx context.Context, taskID string) error {
	m.record("UpdateProgress", map[string]any{"taskID": taskID})
	return nil
}

func (m *mockSessionTracker) EndSession(ctx context.Context, taskID string) error {
	m.record("EndSession", map[string]any{"taskID": taskID})
	return nil
}

// mockEscalationCreator records escalation creation calls.
type mockEscalationCreator struct {
	mu    sync.Mutex
	calls []mockCall
}

func (m *mockEscalationCreator) record(method string, args map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, mockCall{method: method, args: args})
}

func (m *mockEscalationCreator) getCalls() []mockCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]mockCall, len(m.calls))
	copy(result, m.calls)
	return result
}

func (m *mockEscalationCreator) CreateEscalation(ctx context.Context, taskID string, question string, options []string, executorName string, metadata map[string]string, contextSummary string, worktreePath string) error {
	m.record("CreateEscalation", map[string]any{
		"taskID":         taskID,
		"question":       question,
		"options":        options,
		"executorName":   executorName,
		"metadata":       metadata,
		"contextSummary": contextSummary,
		"worktreePath":   worktreePath,
	})
	return nil
}

// helper to send events and wait for processor to drain the channel.
func processEvents(p *Processor, events ...executor.Event) {
	ch := make(chan executor.Event, len(events))
	for _, e := range events {
		ch <- e
	}
	close(ch)
	p.Process(context.Background(), ch)
}

func TestEventProcessor_ProgressEvent(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	p := NewProcessor(tasks, sessions, esc)

	processEvents(p, executor.ProgressEvent{
		TaskID:     "task-1",
		Percentage: 50,
		Message:    "halfway there",
	})

	// Should update session progress and log task progress.
	sessionCalls := sessions.getCalls()
	if len(sessionCalls) != 1 {
		t.Fatalf("expected 1 session call, got %d", len(sessionCalls))
	}
	if sessionCalls[0].method != "UpdateProgress" {
		t.Errorf("expected UpdateProgress, got %s", sessionCalls[0].method)
	}
	if sessionCalls[0].args["taskID"] != "task-1" {
		t.Errorf("expected taskID task-1, got %v", sessionCalls[0].args["taskID"])
	}

	taskCalls := tasks.getCalls()
	if len(taskCalls) != 1 {
		t.Fatalf("expected 1 task call, got %d", len(taskCalls))
	}
	if taskCalls[0].method != "LogProgress" {
		t.Errorf("expected LogProgress, got %s", taskCalls[0].method)
	}
	if taskCalls[0].args["taskID"] != "task-1" {
		t.Errorf("expected taskID task-1, got %v", taskCalls[0].args["taskID"])
	}
	if taskCalls[0].args["percentage"] != 50 {
		t.Errorf("expected percentage 50, got %v", taskCalls[0].args["percentage"])
	}
	if taskCalls[0].args["notes"] != "halfway there" {
		t.Errorf("expected notes 'halfway there', got %v", taskCalls[0].args["notes"])
	}
}

func TestEventProcessor_CompleteEvent(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	p := NewProcessor(tasks, sessions, esc)

	processEvents(p, executor.CompleteEvent{
		TaskID: "task-2",
		Evidence: []executor.Evidence{
			{Type: executor.EvidenceTypeLog, Content: "all tests passed", Source: "test-runner"},
		},
	})

	// Should complete task and end session.
	taskCalls := tasks.getCalls()
	if len(taskCalls) != 1 {
		t.Fatalf("expected 1 task call, got %d", len(taskCalls))
	}
	if taskCalls[0].method != "CompleteTask" {
		t.Errorf("expected CompleteTask, got %s", taskCalls[0].method)
	}
	if taskCalls[0].args["taskID"] != "task-2" {
		t.Errorf("expected taskID task-2, got %v", taskCalls[0].args["taskID"])
	}
	// Summary should include evidence.
	summary := taskCalls[0].args["summary"].(string)
	if summary == "" {
		t.Error("expected non-empty summary")
	}

	sessionCalls := sessions.getCalls()
	if len(sessionCalls) != 1 {
		t.Fatalf("expected 1 session call, got %d", len(sessionCalls))
	}
	if sessionCalls[0].method != "EndSession" {
		t.Errorf("expected EndSession, got %s", sessionCalls[0].method)
	}
	if sessionCalls[0].args["taskID"] != "task-2" {
		t.Errorf("expected taskID task-2, got %v", sessionCalls[0].args["taskID"])
	}
}

func TestEventProcessor_FailedEvent(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	p := NewProcessor(tasks, sessions, esc)

	processEvents(p, executor.FailedEvent{
		TaskID:       "task-3",
		Reason:       "compilation error",
		AttemptCount: 2,
	})

	// Should fail task and end session.
	taskCalls := tasks.getCalls()
	if len(taskCalls) != 1 {
		t.Fatalf("expected 1 task call, got %d", len(taskCalls))
	}
	if taskCalls[0].method != "FailTask" {
		t.Errorf("expected FailTask, got %s", taskCalls[0].method)
	}
	if taskCalls[0].args["taskID"] != "task-3" {
		t.Errorf("expected taskID task-3, got %v", taskCalls[0].args["taskID"])
	}
	reason := taskCalls[0].args["reason"].(string)
	if reason != "compilation error (attempt 2)" {
		t.Errorf("expected reason with attempt count, got %q", reason)
	}

	sessionCalls := sessions.getCalls()
	if len(sessionCalls) != 1 {
		t.Fatalf("expected 1 session call, got %d", len(sessionCalls))
	}
	if sessionCalls[0].method != "EndSession" {
		t.Errorf("expected EndSession, got %s", sessionCalls[0].method)
	}
}

func TestEventProcessor_EscalateEvent(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	p := NewProcessor(tasks, sessions, esc)

	processEvents(p, executor.EscalateEvent{
		TaskID:   "task-4",
		Question: "Which approach should we use?",
		Options:  []string{"A", "B", "C"},
		Metadata: map[string]string{
			"workflow_state": "waiting_for_human",
			"worktree_path":  "/tmp/task-4",
		},
	})

	// Should pause task and create escalation.
	taskCalls := tasks.getCalls()
	if len(taskCalls) != 1 {
		t.Fatalf("expected 1 task call, got %d", len(taskCalls))
	}
	if taskCalls[0].method != "PauseTask" {
		t.Errorf("expected PauseTask, got %s", taskCalls[0].method)
	}
	if taskCalls[0].args["taskID"] != "task-4" {
		t.Errorf("expected taskID task-4, got %v", taskCalls[0].args["taskID"])
	}

	escCalls := esc.getCalls()
	if len(escCalls) != 1 {
		t.Fatalf("expected 1 escalation call, got %d", len(escCalls))
	}
	if escCalls[0].method != "CreateEscalation" {
		t.Errorf("expected CreateEscalation, got %s", escCalls[0].method)
	}
	if escCalls[0].args["taskID"] != "task-4" {
		t.Errorf("expected taskID task-4, got %v", escCalls[0].args["taskID"])
	}
	if escCalls[0].args["question"] != "Which approach should we use?" {
		t.Errorf("unexpected question: %v", escCalls[0].args["question"])
	}
	metadata, ok := escCalls[0].args["metadata"].(map[string]string)
	if !ok {
		t.Fatalf("metadata type = %T, want map[string]string", escCalls[0].args["metadata"])
	}
	if metadata["workflow_state"] != "waiting_for_human" {
		t.Errorf("workflow_state = %q, want %q", metadata["workflow_state"], "waiting_for_human")
	}
	if metadata["worktree_path"] != "/tmp/task-4" {
		t.Errorf("worktree_path = %q, want %q", metadata["worktree_path"], "/tmp/task-4")
	}
}

func TestEventProcessor_MultipleEvents(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	p := NewProcessor(tasks, sessions, esc)

	processEvents(p,
		executor.ProgressEvent{TaskID: "task-5", Percentage: 25, Message: "starting"},
		executor.ProgressEvent{TaskID: "task-5", Percentage: 75, Message: "almost done"},
		executor.CompleteEvent{TaskID: "task-5"},
	)

	taskCalls := tasks.getCalls()
	if len(taskCalls) != 3 {
		t.Fatalf("expected 3 task calls, got %d", len(taskCalls))
	}
	if taskCalls[0].method != "LogProgress" {
		t.Errorf("expected LogProgress, got %s", taskCalls[0].method)
	}
	if taskCalls[1].method != "LogProgress" {
		t.Errorf("expected LogProgress, got %s", taskCalls[1].method)
	}
	if taskCalls[2].method != "CompleteTask" {
		t.Errorf("expected CompleteTask, got %s", taskCalls[2].method)
	}
}

func TestEventProcessor_ContextCancellation(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	p := NewProcessor(tasks, sessions, esc)

	ctx, cancel := context.WithCancel(context.Background())

	// Create a channel that won't be closed.
	ch := make(chan executor.Event, 1)
	ch <- executor.ProgressEvent{TaskID: "task-6", Percentage: 10, Message: "start"}

	done := make(chan struct{})
	go func() {
		p.Process(ctx, ch)
		close(done)
	}()

	// Give the processor time to consume the buffered event before cancelling.
	time.Sleep(50 * time.Millisecond)

	// Cancel context; processor should exit.
	cancel()
	<-done

	// The buffered event may or may not have been processed depending on
	// goroutine scheduling. Just verify the processor exits cleanly.
	taskCalls := tasks.getCalls()
	if len(taskCalls) > 1 {
		t.Fatalf("expected at most 1 task call, got %d", len(taskCalls))
	}
}

func TestEventProcessor_ErrorHandling(t *testing.T) {
	// Verify processor continues processing even when callbacks return errors.
	tasks := &errorTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	p := NewProcessor(tasks, sessions, esc)

	processEvents(p,
		executor.ProgressEvent{TaskID: "task-7", Percentage: 50, Message: "will error"},
		executor.CompleteEvent{TaskID: "task-7"},
	)

	// Processor should not panic; session calls should still happen.
	sessionCalls := sessions.getCalls()
	// UpdateProgress for the progress event + EndSession for the complete event.
	if len(sessionCalls) != 2 {
		t.Fatalf("expected 2 session calls, got %d", len(sessionCalls))
	}
}

// mockCostRecorder records cost recording calls.
type mockCostRecorder struct {
	mu    sync.Mutex
	calls []costRecordCall
}

type costRecordCall struct {
	taskID       string
	executorName string
	usage        *executor.TokenUsage
}

func (m *mockCostRecorder) RecordUsage(_ context.Context, taskID string, executorName string, usage *executor.TokenUsage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, costRecordCall{taskID: taskID, executorName: executorName, usage: usage})
	return nil
}

func (m *mockCostRecorder) getCalls() []costRecordCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]costRecordCall, len(m.calls))
	copy(result, m.calls)
	return result
}

func TestEventProcessorRecordsCost(t *testing.T) {
	t.Run("complete event with usage records cost", func(t *testing.T) {
		tasks := &mockTaskUpdater{}
		sessions := &mockSessionTracker{}
		esc := &mockEscalationCreator{}
		costs := &mockCostRecorder{}

		p := NewProcessor(tasks, sessions, esc)
		p.SetCostRecorder(costs)

		processEvents(p, executor.CompleteEvent{
			TaskID: "task-cost-1",
			Evidence: []executor.Evidence{
				{Type: executor.EvidenceTypeLog, Content: "done"},
			},
			Usage: &executor.TokenUsage{
				InputTokens:  25000,
				OutputTokens: 8000,
				Model:        "claude-sonnet-4-20250514",
			},
		})

		costCalls := costs.getCalls()
		if len(costCalls) != 1 {
			t.Fatalf("expected 1 cost call, got %d", len(costCalls))
		}
		if costCalls[0].taskID != "task-cost-1" {
			t.Errorf("taskID: got %q, want %q", costCalls[0].taskID, "task-cost-1")
		}
		if costCalls[0].usage.InputTokens != 25000 {
			t.Errorf("InputTokens: got %d, want %d", costCalls[0].usage.InputTokens, 25000)
		}
		if costCalls[0].usage.OutputTokens != 8000 {
			t.Errorf("OutputTokens: got %d, want %d", costCalls[0].usage.OutputTokens, 8000)
		}
		if costCalls[0].usage.Model != "claude-sonnet-4-20250514" {
			t.Errorf("Model: got %q, want %q", costCalls[0].usage.Model, "claude-sonnet-4-20250514")
		}
	})

	t.Run("complete event without usage skips cost", func(t *testing.T) {
		tasks := &mockTaskUpdater{}
		sessions := &mockSessionTracker{}
		esc := &mockEscalationCreator{}
		costs := &mockCostRecorder{}

		p := NewProcessor(tasks, sessions, esc)
		p.SetCostRecorder(costs)

		processEvents(p, executor.CompleteEvent{
			TaskID: "task-cost-2",
		})

		costCalls := costs.getCalls()
		if len(costCalls) != 0 {
			t.Fatalf("expected 0 cost calls for event without usage, got %d", len(costCalls))
		}
	})

	t.Run("failed event with usage records cost", func(t *testing.T) {
		tasks := &mockTaskUpdater{}
		sessions := &mockSessionTracker{}
		esc := &mockEscalationCreator{}
		costs := &mockCostRecorder{}

		p := NewProcessor(tasks, sessions, esc)
		p.SetCostRecorder(costs)

		processEvents(p, executor.FailedEvent{
			TaskID:       "task-cost-3",
			Reason:       "timeout",
			AttemptCount: 1,
			Usage: &executor.TokenUsage{
				InputTokens:  5000,
				OutputTokens: 200,
				Model:        "claude-sonnet-4-20250514",
			},
		})

		costCalls := costs.getCalls()
		if len(costCalls) != 1 {
			t.Fatalf("expected 1 cost call, got %d", len(costCalls))
		}
		if costCalls[0].taskID != "task-cost-3" {
			t.Errorf("taskID: got %q, want %q", costCalls[0].taskID, "task-cost-3")
		}
	})

	t.Run("no cost recorder set skips gracefully", func(t *testing.T) {
		tasks := &mockTaskUpdater{}
		sessions := &mockSessionTracker{}
		esc := &mockEscalationCreator{}

		p := NewProcessor(tasks, sessions, esc)
		// Do NOT set cost recorder.

		// Should not panic.
		processEvents(p, executor.CompleteEvent{
			TaskID: "task-cost-4",
			Usage: &executor.TokenUsage{
				InputTokens:  1000,
				OutputTokens: 500,
				Model:        "test-model",
			},
		})

		// If we get here without panic, the test passes.
		taskCalls := tasks.getCalls()
		if len(taskCalls) != 1 {
			t.Fatalf("expected 1 task call, got %d", len(taskCalls))
		}
	})
}

// errorTaskUpdater always returns errors.
type errorTaskUpdater struct{}

func (e *errorTaskUpdater) LogProgress(_ context.Context, _ string, _ int, _ string) error {
	return fmt.Errorf("log progress error")
}
func (e *errorTaskUpdater) CompleteTask(_ context.Context, _ string, _ string) error {
	return fmt.Errorf("complete task error")
}
func (e *errorTaskUpdater) FailTask(_ context.Context, _ string, _ string) error {
	return fmt.Errorf("fail task error")
}
func (e *errorTaskUpdater) PauseTask(_ context.Context, _ string) error {
	return fmt.Errorf("pause task error")
}
