package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeWorkspaceRecoveryHoldsValidatesRows(t *testing.T) {
	for _, tc := range []struct{ name, row string }{
		{"null_task", `{"task_id":null,"reason":"record_unreadable"}`},
		{"zero_generation", `{"lease_generation":"0","reason":"record_unreadable"}`},
		{"negative_generation", `{"lease_generation":"-1","reason":"record_unreadable"}`},
		{"non_integer_generation", `{"lease_generation":"1.5","reason":"record_unreadable"}`},
		{"invalid_fingerprint", `{"lease_fingerprint":"not-a-digest","reason":"record_unreadable"}`},
		{"empty_fingerprint", `{"lease_fingerprint":"","reason":"record_unreadable"}`},
		{"zero_attempt", `{"attempt":0,"reason":"record_unreadable"}`},
		{"negative_attempt", `{"attempt":-1,"reason":"record_unreadable"}`},
		{"empty_reason", `{"lease_generation":"1","reason":""}`},
		{"free_text_reason", `{"lease_generation":"1","reason":"could not open /private/location"}`},
		{"relative_source", `{"reason":"record_unreadable","source_root":"checkout"}`},
		{"noncanonical_source", `{"reason":"record_unreadable","source_root":"/checkout/../other"}`},
		{"relative_locator", `{"reason":"record_unreadable","runtime_locator":"runtime"}`},
		{"malformed_host", `{"reason":"record_unreadable","host":{"scope_id":"unknown"}}`},
		{"null_host", `{"reason":"record_unreadable","host":null}`},
		{"noncanonical_locator", `{"reason":"record_unreadable","runtime_locator":"/runtime//workspaces"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeWorkspaceRecoveryHolds(json.RawMessage(`{"holds":[{"run_id":"fixture-run",` + tc.row[1:] + `]}`)); err == nil {
				t.Fatal("malformed hold was accepted")
			}
		})
	}
	fingerprint := strings.Repeat("a", 64)
	result, err := DecodeWorkspaceRecoveryHolds(json.RawMessage(`{"holds":[
		{"run_id":"first-run","lease_generation":"1","lease_fingerprint":"` + fingerprint + `","attempt":1,"reason":"record_unreadable","source_root":"/checkout","runtime_locator":"/runtime/workspaces"},
		{"run_id":"old-run","reason":"retirement_evidence_unreadable"}
	]}`))
	if err != nil || len(result.Holds) != 2 {
		t.Fatalf("valid holds refused: %+v, %v", result, err)
	}
	if hold := result.Holds[0]; hold.LeaseGeneration != "1" || hold.SourceRoot != "/checkout" || hold.RuntimeLocator != "/runtime/workspaces" {
		t.Fatalf("decoder lost supplied provenance: %+v", hold)
	}
	if hold := result.Holds[0]; hold.LeaseFingerprint != fingerprint || hold.Attempt == nil || *hold.Attempt != 1 {
		t.Fatalf("decoder lost supplied acquisition identity: %+v", hold)
	}
	if hold := result.Holds[1]; hold.LeaseGeneration != "" || hold.SourceRoot != "" || hold.RuntimeLocator != "" {
		t.Fatalf("decoder invented missing provenance: %+v", hold)
	}
}

func TestDecodeWorkspaceRecoveryHoldsEnvelope(t *testing.T) {
	if result, err := DecodeWorkspaceRecoveryHolds(json.RawMessage(`{"holds":[]}`)); err != nil || result.Holds == nil || len(result.Holds) != 0 {
		t.Fatalf("verified empty inventory refused: %+v, %v", result, err)
	}
	for _, raw := range []string{
		`null`, `{}`, `{"holds":null}`, `{"holds":[null]}`, `{"version":2,"holds":[]}`,
		`{"holds":[{"reason":"record_unreadable"}]}`,
		`{"holds":[{"run_id":"run","reason":"record_unreadable"},{"reason":"other_hold"}]}`,
	} {
		if result, err := DecodeWorkspaceRecoveryHolds(json.RawMessage(raw)); err == nil || result.Holds != nil {
			t.Errorf("malformed inventory produced a usable result: %s, %+v, %v", raw, result, err)
		}
	}
}
