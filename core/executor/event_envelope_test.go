package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

type eventTestSink struct {
	mu      sync.Mutex
	events  []RunEvent
	failure error
}

func (s *eventTestSink) Deliver(_ context.Context, e RunEvent) (EventReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
	if s.failure != nil {
		return EventReceipt{}, s.failure
	}
	copy, err := FreezeRunEvent(e)
	return EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only", Event: &copy}, err
}
func eventTestBinding() LeaseBinding {
	ref := LeaseRef{Token: "private-envelope-bearer", Generation: "opaque-epoch"}
	return LeaseBinding{Run: RunBinding{RunID: "envelope-run", Attempt: 7, Placement: "adhoc", DispatchedAt: time.Now().UTC(), Lease: ref}, Lease: ref}
}
func TestEventEnvelopeOpenRoundTrip(t *testing.T) {
	sink := &eventTestSink{}
	session, err := NewRunEventSession(eventTestBinding(), sink, 15)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := session.Deliver(t.Context(), RunEvent{Kind: "future-observation", Payload: json.RawMessage(`{"integer":9007199254740993,"nested":{"known":false}}`), Extensions: map[string]json.RawMessage{"future": json.RawMessage(`{"unknown":true}`)}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(receipt.Event)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"stage":null`)) || !bytes.Contains(data, []byte(`9007199254740993`)) || !bytes.Contains(data, []byte(`"future"`)) {
		t.Fatalf("open envelope lost data: %s", data)
	}
	var copy RunEvent
	if err := json.Unmarshal(data, &copy); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "stage")
	invalid, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(invalid, &copy); err == nil {
		t.Fatal("missing required stage accepted")
	}
	receipt.Event.Payload = json.RawMessage(`{"changed":true}`)
	_, known := session.Observation()
	if bytes.Contains(known[0].Event.Payload, []byte("changed")) {
		t.Fatal("caller mutated session's frozen receipt")
	}
}
func TestEventSessionOrderedDelivery(t *testing.T) {
	sink := &eventTestSink{}
	session, err := NewRunEventSession(eventTestBinding(), sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := session.Deliver(t.Context(), RunEvent{Kind: "output_tail", Payload: json.RawMessage(`{"Output":"bounded"}`)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for i, e := range sink.events {
		if e.Sequence != uint64(i+1) {
			t.Fatal("producer delivery was reordered")
		}
	}
	original := sink.events[0]
	receipt, err := session.Deliver(t.Context(), original)
	if err != nil || receipt.EventID != original.EventID || len(sink.events) != 8 {
		t.Fatal("exact retry duplicated a physical effect")
	}
	original.Payload = json.RawMessage(`{"Output":"changed"}`)
	if _, err := session.Deliver(t.Context(), original); err == nil {
		t.Fatal("conflicting retry accepted")
	}
}
func TestEventSinkLeafLayering(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "wefthq.dev/weft/core/executor")
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("leaf dependency proof failed: %v\n%s", err, data)
	}
	for _, line := range strings.Fields(string(data)) {
		if line == "wefthq.dev/weft/core/worker" {
			t.Fatal("executor event leaf imports worker")
		}
	}
	t.Logf("go list -deps leaf (rc 0):\n%s", data)
}
func TestLegacyEventSinkRequiredErrors(t *testing.T) {
	sink := &eventTestSink{failure: errors.New("unavailable")}
	session, err := NewRunEventSession(eventTestBinding(), sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = session.Deliver(t.Context(), RunEvent{Kind: "gate_evaluation", Payload: json.RawMessage(`{"gate_name":"opaque"}`)})
	var delivery *SinkDeliveryError
	if !errors.As(err, &delivery) || session.CheckWorkflowEffects() == nil {
		t.Fatal("required error was swallowed")
	}
	before := len(sink.events)
	if _, err := session.Deliver(t.Context(), RunEvent{Kind: "progress", Payload: json.RawMessage(`{"percentage":90}`)}); err == nil || len(sink.events) != before {
		t.Fatal("required failure admitted another workflow report")
	}
}
