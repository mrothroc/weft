package executor

import (
	"context"
	"testing"
	"time"
)

type panicEventSink struct{ panicValue any }

func (s *panicEventSink) Deliver(_ context.Context, e RunEvent) (EventReceipt, error) {
	if s.panicValue != nil {
		panic(s.panicValue)
	}
	return EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}
func TestRunEventSessionOriginalPanic(t *testing.T) {
	sentinel := &struct{ message string }{"original sink panic"}
	sink := &panicEventSink{panicValue: sentinel}
	session, err := NewRunEventSession(eventTestBinding(), sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if got := recover(); got != sentinel {
				t.Errorf("original panic masked: got %v want %v", got, sentinel)
			}
		}()
		_, _ = session.Deliver(t.Context(), RunEvent{Kind: "progress", Payload: []byte(`{}`)})
	}()
	sink.panicValue = nil
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := session.Deliver(ctx, RunEvent{Kind: "progress", Payload: []byte(`{}`)}); err != nil {
		t.Fatalf("delivery wedged after panic: %v", err)
	}
	if err := session.Drain(ctx); err != nil {
		t.Fatalf("drain wedged after panic: %v", err)
	}
}
