package daemonproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func authenticatedCommandFixture(t *testing.T, command json.RawMessage) TaskAdhocParams {
	t.Helper()
	p := taskAdhocWireFixture(t)
	p.Intent.Command = command
	raw, err := json.Marshal(struct {
		Version int             `json:"version"`
		Kind    string          `json:"kind"`
		Value   TaskAdhocIntent `json:"value"`
	}{1, p.Operation.Kind, p.Intent})
	if err != nil {
		t.Fatal(err)
	}
	p.Operation.Payload = raw
	sum := sha256.Sum256(raw)
	p.Operation.Digest = hex.EncodeToString(sum[:])
	return p
}
func TestTaskAdhocCommandLargeIntegerForgeryRefused(t *testing.T) {
	low := strconv.FormatUint(uint64(1)<<53, 10)
	high := strconv.FormatUint((uint64(1)<<53)+1, 10)
	p := authenticatedCommandFixture(t, json.RawMessage(`{"counter":`+low+`}`))
	p.Intent.Command = json.RawMessage(`{"counter":` + high + `}`)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeArchivedTaskAdhocParams(raw); err == nil {
		t.Fatal("command with changed large integer admitted as authenticated intent")
	}
}
func TestTaskAdhocCommandKeyOrderAccepted(t *testing.T) {
	p := authenticatedCommandFixture(t, json.RawMessage(`{"a":1,"b":2}`))
	p.Intent.Command = json.RawMessage(`{"b":2,"a":1}`)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeArchivedTaskAdhocParams(raw); err != nil {
		t.Fatalf("key-order-only command difference refused: %v", err)
	}
}
func requireInvalidTaskParams(t *testing.T, err error) {
	t.Helper()
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != CodeInvalidParams {
		t.Fatalf("missing typed INVALID_PARAMS refusal: %v", err)
	}
}
func TestTaskAdhocReceiptValidationTypedRefusal(t *testing.T) {
	for _, kind := range []string{"reference", "phase"} {
		t.Run(kind, func(t *testing.T) {
			p, r := escalationReceiptFixture(t)
			if kind == "reference" {
				r.BindingID = "foreign"
			} else {
				r.Phase = "unknown"
			}
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			_, err = DecodeArchivedTaskAdhocReceipt(raw, p)
			requireInvalidTaskParams(t, err)
		})
	}
}
func TestTaskAdhocOperationIDRejectsBlankAndNUL(t *testing.T) {
	for _, id := range []string{"", " \t\n", "bad\x00id"} {
		t.Run(strconv.Quote(id), func(t *testing.T) {
			p := taskAdhocWireFixture(t)
			p.Operation.ID = id
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			_, err = DecodeArchivedTaskAdhocParams(raw)
			requireInvalidTaskParams(t, err)
		})
	}
	// Identifiers stay opaque; ordinary interior spaces are not normalized away.
	p := taskAdhocWireFixture(t)
	p.Operation.ID = "opaque operation"
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeArchivedTaskAdhocParams(raw)
	if err != nil || got.Operation.ID != p.Operation.ID {
		t.Fatalf("opaque identifier changed: %+v %v", got.Operation, err)
	}
}
