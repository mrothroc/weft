package executor

import (
	"context"
	"testing"
	"time"
)

func TestMockExecutor_ProgressThenComplete(t *testing.T) {
	exec := NewMockExecutor(
		ProgressEvent{Action: ActionProgress, TaskID: "t1", Percentage: 50, Message: "halfway"},
		CompleteEvent{Action: ActionComplete, TaskID: "t1"},
	)

	ch, err := exec.Execute(context.Background(), "", &Quest{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var events []Event
	for e := range ch {
		events = append(events, e)
	}

	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].Type() != string(ActionProgress) {
		t.Errorf("event[0] type = %q, want %q", events[0].Type(), ActionProgress)
	}
	if events[1].Type() != string(ActionComplete) {
		t.Errorf("event[1] type = %q, want %q", events[1].Type(), ActionComplete)
	}
}

func TestMockExecutor_Failed(t *testing.T) {
	exec := NewMockExecutor(
		FailedEvent{Action: ActionFailed, TaskID: "t1", Reason: "compilation error"},
	)

	ch, err := exec.Execute(context.Background(), "", &Quest{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var events []Event
	for e := range ch {
		events = append(events, e)
	}

	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type() != string(ActionFailed) {
		t.Errorf("type = %q, want %q", events[0].Type(), ActionFailed)
	}
}

func TestMockExecutor_Escalate(t *testing.T) {
	exec := NewMockExecutor(
		EscalateEvent{Action: ActionEscalate, TaskID: "t1", Question: "Which API?", Options: []string{"REST", "gRPC"}},
	)

	ch, err := exec.Execute(context.Background(), "", &Quest{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(ch)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type() != string(ActionEscalate) {
		t.Errorf("type = %q, want %q", events[0].Type(), ActionEscalate)
	}
}

func TestMockExecutor_ContextCancellation(t *testing.T) {
	exec := NewMockExecutorWithDelays(
		WithDelay(ProgressEvent{Action: ActionProgress, TaskID: "t1", Percentage: 25}, 50*time.Millisecond),
		WithDelay(ProgressEvent{Action: ActionProgress, TaskID: "t1", Percentage: 50}, 500*time.Millisecond),
		WithDelay(CompleteEvent{Action: ActionComplete, TaskID: "t1"}, 500*time.Millisecond),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	ch, err := exec.Execute(ctx, "", &Quest{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(ch)
	if len(events) >= 3 {
		t.Errorf("expected fewer than 3 events (context should cancel), got %d", len(events))
	}
}

func TestMockExecutor_NoEvents(t *testing.T) {
	exec := NewMockExecutor()

	ch, err := exec.Execute(context.Background(), "", &Quest{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(ch)
	if len(events) != 0 {
		t.Errorf("expected 0 events, got %d", len(events))
	}
}

func collectEvents(ch <-chan Event) []Event {
	var events []Event
	for e := range ch {
		events = append(events, e)
	}
	return events
}
