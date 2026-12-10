package weftlocal

import (
	"errors"
	"testing"
)

func TestAttestationFindingsStrictRule(t *testing.T) {
	_, err := decodeAttestationFindings([]byte(`[] []`))
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Details["error_kind"] != "strict_json_upgrade_required" || pe.Details["rule"] != "single_value" {
		t.Fatalf("strict findings classification: %v", err)
	}
}
