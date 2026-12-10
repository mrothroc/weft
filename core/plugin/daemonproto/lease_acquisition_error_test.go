package daemonproto

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestLeaseAcquisitionErrorWire(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		phase := "task_read"
		if unknown {
			phase = "commit"
		}
		wire := LeaseAcquisitionFailure(phase, "store_busy", unknown)
		want := "LEASE_PREPARATION_FAILED"
		if unknown {
			want = "LEASE_OUTCOME_UNKNOWN"
		}
		if wire.Code != want {
			t.Fatalf("code changed: %s", wire.Code)
		}
		raw, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "lease_token") {
			t.Fatal("error exposed grant bearer")
		}
		var transported transport.ProtocolError
		if err := json.Unmarshal(raw, &transported); err != nil {
			t.Fatal(err)
		}
		decoded := DecodeLeaseAcquisitionError(&transported)
		var facts *LeaseAcquisitionError
		if !errors.As(decoded, &facts) || facts.Phase != phase || facts.Category != "store_busy" {
			t.Fatalf("lost typed acquisition error: %v", decoded)
		}
		if errors.Is(decoded, executor.ErrNoTasks) || errors.Is(decoded, executor.ErrLeaseLost) {
			t.Fatal("acquisition failure became no-work or lease loss")
		}
	}
}
func TestLeaseAcquisitionErrorRejectsMalformedFacts(t *testing.T) {
	for _, change := range []func(*transport.ProtocolError){
		func(w *transport.ProtocolError) { delete(w.Details, "phase") },
		func(w *transport.ProtocolError) { w.Details["category"] = "anything" },
		func(w *transport.ProtocolError) { w.Details["outcome"] = "unknown" },
		func(w *transport.ProtocolError) { w.Details["extra"] = "unexpected" },
	} {
		wire := LeaseAcquisitionFailure("bind", "store_busy", false)
		change(wire)
		decoded := DecodeLeaseAcquisitionError(wire)
		var facts *LeaseAcquisitionError
		var protocol *transport.ProtocolError
		if errors.As(decoded, &facts) || !errors.As(decoded, &protocol) || protocol.Code != CodeInternal {
			t.Errorf("malformed facts accepted: %v", decoded)
		}
	}
}
