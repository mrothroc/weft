package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

// sanitizedPlacementError models the host ingress sanitizer: it consumes the
// captured original with a strict envelope validator and keeps only a safe copy
// bound to the validated digest, exactly as the stdio transport hands the error
// to its caller.
func sanitizedPlacementError(t *testing.T, code, details string) *transport.ProtocolError {
	t.Helper()
	original := placementTestError(t, code, details)
	safe := &transport.ProtocolError{Code: original.Code, Message: "sanitized", Details: original.Details}
	original.CopyValidatedErrorEvidence(safe, func(raw []byte, id string) bool {
		var response transport.Response
		return jsonstrict.Decode(raw, &response, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes)) == nil &&
			response.RequestID == id && response.Error != nil
	})
	if !safe.HasValidatedErrorEvidence() {
		t.Fatal("fixture: sanitized copy carries no validated evidence")
	}
	return safe
}

func TestPlacementRefusalDecodesAfterHostIngress(t *testing.T) {
	refusal := &PlacementProviderRefusalError{Placement: "edge", ProviderCode: "ENGINE_NOT_IN_IMAGE", Retryable: false, ProviderDetails: map[string]any{"count": int32(2)}}
	encoded, err := EncodePlacementError(refusal)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(encoded.Details)
	got, err := DecodePlacementProviderRefusal(sanitizedPlacementError(t, encoded.Code, string(raw)), "edge")
	if err != nil || got.ProviderCode != "ENGINE_NOT_IN_IMAGE" || got.Retryable || len(got.ProviderDetails) != 1 {
		t.Fatalf("sanitized provider refusal: %+v, %v", got, err)
	}

	for name, details := range map[string]string{
		"other_placement":   `{"placement":"other","provider_code":"X","retryable":false}`,
		"missing_retryable": `{"placement":"edge","provider_code":"X"}`,
		"decimal":           `{"placement":"edge","provider_code":"X","retryable":false,"provider_details":{"value":1.0}}`,
		"unknown_outer":     `{"placement":"edge","provider_code":"X","retryable":false,"data":true}`,
		"oversize":          `{"placement":"edge","provider_code":"X","retryable":false,"provider_details":{"value":"` + strings.Repeat("a", 4096) + `"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodePlacementProviderRefusal(sanitizedPlacementError(t, "PLACEMENT_PROVIDER_REFUSED", details), "edge"); err == nil {
				t.Fatal("sanitized copy admitted an invalid refusal")
			}
		})
	}
	t.Run("mutated_after_validation", func(t *testing.T) {
		safe := sanitizedPlacementError(t, encoded.Code, string(raw))
		safe.Details["retryable"] = true
		if _, err := DecodePlacementProviderRefusal(safe, "edge"); err == nil {
			t.Fatal("mutated details kept authority")
		}
	})

	expected := PlacementTerminalReceiptParams{RunAdmission: executor.RunAdmission{RunID: "run", Placement: "edge", DispatchedAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}, AdmissionKey: "key", DedupNamespaceID: "namespace"}
	expired, err := EncodePlacementError(&WorkspaceAdmissionExpiredError{PlacementTerminalReceiptParams: expected})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(expired.Details)
	if got, err := DecodeWorkspaceAdmissionExpired(sanitizedPlacementError(t, expired.Code, string(raw)), expected); err != nil || got.RunAdmission.RunID != "run" {
		t.Fatalf("sanitized workspace expiry: %+v, %v", got, err)
	}
	expected.RunAdmission.RunID = "other"
	if _, err := DecodeWorkspaceAdmissionExpired(sanitizedPlacementError(t, expired.Code, string(raw)), expected); err == nil {
		t.Fatal("sanitized expiry accepted the wrong run")
	}
}

func TestValidPlacementImageSelection(t *testing.T) {
	for value, want := range map[string]bool{
		"images/example-1": true, "a": true, "A.b_c/d-e": true,
		"": false, "-a": false, "a b": false, "a:b": false, "é": false,
		strings.Repeat("a", MaxPlacementImageSelectionBytes):   true,
		strings.Repeat("a", MaxPlacementImageSelectionBytes+1): false,
	} {
		if got := ValidPlacementImageSelection(value); got != want {
			t.Fatalf("ValidPlacementImageSelection(%q)=%t, want %t", value, got, want)
		}
	}
}
