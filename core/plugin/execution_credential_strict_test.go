package plugin

import (
	"strings"
	"testing"
)

func TestCredentialCaseVariantOverride(t *testing.T) {
	raw := []byte(`{"version":1,"scope_id":"scope","subject_id":"subject","ttl_seconds":60,"TTL_SECONDS":120}`)
	if _, err := DecodeExecutionCredentialRequest(raw); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}

func TestCredentialStrictRule(t *testing.T) {
	_, err := DecodeExecutionCredentialRequest([]byte(`{"Version":1}`))
	pe, ok := err.(*ProtocolError)
	if !ok || pe.Details["error_kind"] != "strict_json_upgrade_required" || pe.Details["rule"] != "field_case" {
		t.Fatalf("redacted strict classification: %v", err)
	}
}
