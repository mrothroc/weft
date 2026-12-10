package executor

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestEventSessionExactRetryNormalizes proves a retry that omits the fields the
// session assigned on first delivery is normalised the same way, while genuine
// conflicts still fail closed.
func TestEventSessionExactRetryNormalizes(t *testing.T) {
	sink := &eventTestSink{}
	session, err := NewRunEventSession(eventTestBinding(), sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	first, err := session.Deliver(t.Context(), RunEvent{Kind: "future-observation", Payload: json.RawMessage(`{"value":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	// (i) only EventID/Kind/Payload: succeeds and returns the original receipt.
	retry, err := session.Deliver(t.Context(), RunEvent{EventID: first.EventID, Kind: "future-observation", Payload: json.RawMessage(`{"value":1}`)})
	if err != nil {
		t.Fatalf("bare retry refused: %v", err)
	}
	if retry.Sequence != first.Sequence {
		t.Fatalf("retry sequence %d, want %d", retry.Sequence, first.Sequence)
	}
	if len(sink.events) != 1 {
		t.Fatalf("retry duplicated a physical effect: %d events", len(sink.events))
	}
	// (ii) a different payload still conflicts.
	if _, err := session.Deliver(t.Context(), RunEvent{EventID: first.EventID, Kind: "future-observation", Payload: json.RawMessage(`{"value":2}`)}); err == nil || !strings.Contains(err.Error(), "conflicting event retry") {
		t.Fatalf("different payload accepted: %v", err)
	}
	// (iii) an explicit different sequence conflicts.
	if _, err := session.Deliver(t.Context(), RunEvent{EventID: first.EventID, Kind: "future-observation", Payload: json.RawMessage(`{"value":1}`), Sequence: first.Sequence + 1}); err == nil || !strings.Contains(err.Error(), "conflicting event retry") {
		t.Fatalf("different sequence accepted: %v", err)
	}
	// (iii) an explicit different producer conflicts.
	if _, err := session.Deliver(t.Context(), RunEvent{EventID: first.EventID, Kind: "future-observation", Payload: json.RawMessage(`{"value":1}`), Producer: "other"}); err == nil || !strings.Contains(err.Error(), "conflicting event retry") {
		t.Fatalf("different producer accepted: %v", err)
	}
	// (iv) a mismatched run binding fails before comparison.
	if _, err := session.Deliver(t.Context(), RunEvent{EventID: first.EventID, Kind: "future-observation", Payload: json.RawMessage(`{"value":1}`), RunID: "other-run"}); !errors.Is(err, ErrInvalidRunBinding) {
		t.Fatalf("mismatched RunID retry: %v", err)
	}
}
