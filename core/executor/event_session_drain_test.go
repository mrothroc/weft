package executor

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

type drainBlockingSink struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *drainBlockingSink) Deliver(ctx context.Context, e RunEvent) (EventReceipt, error) {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
	case <-ctx.Done():
		return EventReceipt{}, ctx.Err()
	}
	copy, err := FreezeRunEvent(e)
	return EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only", Event: &copy}, err
}

// TestDrainDetachesCancellationWithDeadline proves a terminal drain honours its
// budget even when the caller's context is already canceled.
func TestDrainDetachesCancellationWithDeadline(t *testing.T) {
	sink := &drainBlockingSink{entered: make(chan struct{}), release: make(chan struct{})}
	session, err := NewRunEventSession(eventTestBinding(), sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	delivered := make(chan error, 1)
	go func() {
		_, err := session.Deliver(context.Background(), RunEvent{Kind: "progress", Payload: json.RawMessage(`{"percentage":1}`)})
		delivered <- err
	}()
	select {
	case <-sink.entered:
	case <-time.After(time.Second):
		t.Fatal("delivery did not enter sink")
	}
	session.BeginTerminalDrain(time.Now().Add(time.Hour))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	drained := make(chan error, 1)
	go func() { drained <- session.Drain(canceled) }()
	close(sink.release)
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("drain with deadline aborted: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("drain did not return")
	}
	if err := <-delivered; err != nil {
		t.Fatalf("in-flight delivery failed: %v", err)
	}
}

// TestDrainWithoutDeadlineUsesCallerCancellation proves an unbounded drain is
// never detached: a canceled caller still aborts it.
func TestDrainWithoutDeadlineUsesCallerCancellation(t *testing.T) {
	sink := &drainBlockingSink{entered: make(chan struct{}), release: make(chan struct{})}
	session, err := NewRunEventSession(eventTestBinding(), sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	delivered := make(chan error, 1)
	go func() {
		_, err := session.Deliver(context.Background(), RunEvent{Kind: "progress", Payload: json.RawMessage(`{"percentage":1}`)})
		delivered <- err
	}()
	select {
	case <-sink.entered:
	case <-time.After(time.Second):
		t.Fatal("delivery did not enter sink")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	drained := make(chan error, 1)
	go func() { drained <- session.Drain(canceled) }()
	select {
	case err := <-drained:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("drain did not return")
	}
	close(sink.release)
	<-delivered
}

// TestDrainWithDeadlineAndNothingPendingReturnsImmediately pins the cost of
// detaching cancellation: with no delivery in flight, a terminal drain reached
// through a canceled context adds no wait, however far away its deadline is.
func TestDrainWithDeadlineAndNothingPendingReturnsImmediately(t *testing.T) {
	session, err := NewRunEventSession(eventTestBinding(), &drainBlockingSink{entered: make(chan struct{}), release: make(chan struct{})}, 1)
	if err != nil {
		t.Fatal(err)
	}
	session.BeginTerminalDrain(time.Now().Add(time.Hour))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	drained := make(chan error, 1)
	go func() { drained <- session.Drain(canceled) }()
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("idle drain failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("idle drain waited toward its deadline instead of returning")
	}
}
