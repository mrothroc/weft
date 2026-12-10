package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// TestReviewWorkerLeaseNoWorkRejectsUnsupportedVersion pins that the no-work
// encoding does not skip the run_contract_version check.
func TestReviewWorkerLeaseNoWorkRejectsUnsupportedVersion(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`), json.RawMessage(`{"run_contract_version":1}`)} {
		if _, err := public.DecodeWorkerLease(raw); err != nil {
			t.Fatalf("control %q rejected: %v", raw, err)
		}
	}
	_, err := public.DecodeWorkerLease(json.RawMessage(`{"run_contract_version":2}`))
	if err == nil {
		t.Fatal("no-work lease accepted an unsupported run_contract_version")
	}
	if !strings.Contains(err.Error(), "run_contract_version") {
		t.Fatalf("unexpected rejection cause: %v", err)
	}
}
