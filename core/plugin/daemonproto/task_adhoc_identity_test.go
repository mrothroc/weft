package daemonproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestTaskAdhocIntentSemanticRunTime(t *testing.T) {
	p := taskAdhocWireFixture(t)
	now := time.Now()
	p.Intent.Authority.Run.DispatchedAt = now
	for _, tc := range []struct {
		name string
		at   time.Time
	}{{"location", now.In(time.FixedZone("fixture", 2*60*60))}, {"monotonic", now.Round(0)}} {
		t.Run(tc.name, func(t *testing.T) {
			right := p.Intent
			right.Authority.Run.DispatchedAt = tc.at
			if !sameTaskAdhocIntent(p.Intent, right) {
				t.Fatal("equal run instant refused")
			}
			right.Authority.Run.Attempt++
			if sameTaskAdhocIntent(p.Intent, right) {
				t.Fatal("changed run attempt admitted")
			}
		})
	}
}
func TestTaskAdhocDecoderEquivalentLocation(t *testing.T) {
	p := taskAdhocWireFixture(t)

	var envelope struct {
		Version int             `json:"version"`
		Kind    string          `json:"kind"`
		Value   TaskAdhocIntent `json:"value"`
	}
	if err := json.Unmarshal(p.Operation.Payload, &envelope); err != nil {
		t.Fatal(err)
	}
	// Keep the authoritative outer stamp UTC; vary only its authenticated copy.
	envelope.Value.Authority.Run.DispatchedAt = envelope.Value.Authority.Run.DispatchedAt.In(time.FixedZone("fixture", 2*60*60))
	payload, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	p.Operation.Payload = payload
	sum := sha256.Sum256(payload)
	p.Operation.Digest = hex.EncodeToString(sum[:])
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeArchivedTaskAdhocParams(raw); err != nil {
		t.Fatalf("equivalent wire instant refused: %v", err)
	}
}
func TestTaskAdhocMissingCommandReturnsInvalidParams(t *testing.T) {
	p := taskAdhocWireFixture(t)
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(p.Operation.Payload, &envelope); err != nil {
		t.Fatal(err)
	}
	var intent map[string]json.RawMessage
	if err := json.Unmarshal(envelope["value"], &intent); err != nil {
		t.Fatal(err)
	}
	delete(intent, "command")
	raw, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	envelope["value"] = raw
	p.Operation.Payload, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(p.Operation.Payload)
	p.Operation.Digest = hex.EncodeToString(sum[:])
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = DecodeArchivedTaskAdhocParams(raw)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != CodeInvalidParams {
		t.Fatalf("command decode lost protocol refusal: %v", err)
	}
}
