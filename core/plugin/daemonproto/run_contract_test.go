package daemonproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

func requireStrictProjectError(t *testing.T, err error) *transport.ProtocolError {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("want typed protocol error, got %T: %v", err, err)
	}
	if pe.Code != CodeInvalidParams || pe.ErrorKind() != "strict_json_upgrade_required" {
		t.Fatalf("want %s/strict_json_upgrade_required, got %s/%s", CodeInvalidParams, pe.Code, pe.ErrorKind())
	}
	return pe
}

func TestStrictProjectErrorPlainErrorCarriesNoRule(t *testing.T) {
	pe := requireStrictProjectError(t, strictProjectError(errors.New("plain failure")))
	if rule, ok := pe.Details["rule"]; ok {
		t.Fatalf("plain error must not carry rule, got %v", rule)
	}
}

func TestStrictProjectErrorWrappedStrictErrorCarriesRule(t *testing.T) {
	wrapped := fmt.Errorf("project: %w", &jsonstrict.Error{Rule: "unknown_field", Path: "$.x"})
	pe := requireStrictProjectError(t, strictProjectError(wrapped))
	if got := pe.Details["rule"]; got != "unknown_field" {
		t.Fatalf("want rule unknown_field, got %v", got)
	}
}

func TestDecodeEnqueueParamsStrictFailureCarriesRule(t *testing.T) {
	raw := json.RawMessage(`{"run_contract_version":1,"request":{"run_admission":{"bogus":1}},"available_executors":["codex"]}`)
	_, err := DecodeEnqueueParams(raw)
	pe := requireStrictProjectError(t, err)
	if got := pe.Details["rule"]; got != "unknown_field" {
		t.Fatalf("want rule unknown_field, got %v", got)
	}
}
