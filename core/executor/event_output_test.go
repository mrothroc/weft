package executor

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type preemptOutputSink struct{ entered chan context.Context }

func (s *preemptOutputSink) Deliver(ctx context.Context, e RunEvent) (EventReceipt, error) {
	if e.Kind == "output_tail" {
		s.entered <- ctx
		<-ctx.Done()
		return EventReceipt{}, ctx.Err()
	}
	return EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}
func TestEventOutputPreemptionReceipt(t *testing.T) {
	for _, boundary := range []string{"progress", "drain"} {
		t.Run(boundary, func(t *testing.T) {
			sink := &preemptOutputSink{entered: make(chan context.Context, 1)}
			session, err := NewRunEventSession(eventTestBinding(), sink, 1)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan EventReceipt, 1)
			go func() {
				receipt, _ := session.Deliver(t.Context(), RunEvent{Kind: "output_tail", Payload: json.RawMessage(`{"output":"diagnostic"}`)})
				done <- receipt
			}()
			select {
			case <-sink.entered:
			case <-time.After(time.Second):
				t.Fatal("output not entered")
			}
			if boundary == "drain" {
				err = session.Drain(t.Context())
			} else {
				_, err = session.Deliver(t.Context(), RunEvent{Kind: "progress", Payload: json.RawMessage(`{"percent":10}`)})
			}
			if err != nil {
				t.Fatal(err)
			}
			receipt := <-done
			if receipt.Accepted || receipt.Guarantee != "delivery-unconfirmed" || receipt.Sequence != 1 {
				t.Fatalf("preempted diagnostic misreported: %+v", receipt)
			}
			_, events := session.Observation()
			if boundary == "progress" && (len(events) != 2 || events[1].Sequence != 2 || !events[1].Accepted) {
				t.Fatalf("required event order lost: %+v", events)
			}
		})
	}
}
