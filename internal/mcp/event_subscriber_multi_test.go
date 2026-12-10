package mcp

import (
	"testing"
	"time"

	"wefthq.dev/weft/internal/taskevents"
)

type compositeSubscriberTestStub struct {
	events      chan taskevents.Event
	subscribed  []string
	closeCalled bool
}

func newCompositeSubscriberTestStub() *compositeSubscriberTestStub {
	return &compositeSubscriberTestStub{
		events: make(chan taskevents.Event, 4),
	}
}

func (s *compositeSubscriberTestStub) Subscribe(taskID string) {
	s.subscribed = append(s.subscribed, taskID)
}

func (s *compositeSubscriberTestStub) Events() <-chan taskevents.Event {
	return s.events
}

func (s *compositeSubscriberTestStub) Close() error {
	if !s.closeCalled {
		s.closeCalled = true
		close(s.events)
	}
	return nil
}

func TestCompositeEventSubscriber_SubscribeAndClose(t *testing.T) {
	first := newCompositeSubscriberTestStub()
	second := newCompositeSubscriberTestStub()

	subscriber := NewCompositeEventSubscriber(first, second)
	composite, ok := subscriber.(*compositeEventSubscriber)
	if !ok {
		t.Fatalf("subscriber type = %T, want *compositeEventSubscriber", subscriber)
	}

	composite.Subscribe("task-123")

	if len(first.subscribed) != 1 || first.subscribed[0] != "task-123" {
		t.Fatalf("first subscribed = %v, want [task-123]", first.subscribed)
	}
	if len(second.subscribed) != 1 || second.subscribed[0] != "task-123" {
		t.Fatalf("second subscribed = %v, want [task-123]", second.subscribed)
	}

	first.events <- taskevents.Event{TaskID: "task-123", Type: taskevents.TaskEventCompleted}
	select {
	case evt := <-composite.Events():
		if evt.TaskID != "task-123" {
			t.Fatalf("event task_id = %q, want %q", evt.TaskID, "task-123")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for composite event")
	}

	if err := composite.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !first.closeCalled || !second.closeCalled {
		t.Fatalf("close propagation failed: first=%v second=%v", first.closeCalled, second.closeCalled)
	}

	select {
	case _, ok := <-composite.Events():
		if ok {
			t.Fatal("expected composite events channel to be closed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for composite events channel close")
	}
}
