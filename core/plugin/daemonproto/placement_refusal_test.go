package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func placementTestError(t *testing.T, code, details string) *transport.ProtocolError {
	t.Helper()
	raw := []byte(`{"type":"response","request_id":"request","error":{"code":"` + code + `","message":"provider text","details":` + details + `}}`)
	var response transport.Response
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&response); err != nil {
		t.Fatal(err)
	}
	response.Error.CaptureResponseErrorWire(raw, "request")
	return response.Error
}

func TestPlacementProviderRefusalDetails(t *testing.T) {
	for _, tc := range []struct{ name, detail string }{
		{"unknown_outer", `,"data":true`},
		{"duplicate_outer", `,"placement":"edge"`},
		{"case_outer", `,"Placement":"edge"`},
		{"duplicate_details", `,"provider_details":{"cost":0,"cost":1}`},
		{"case_details", `,"provider_details":{"cost":0,"Cost":1}`},
		{"long_key", `,"provider_details":{"` + strings.Repeat("a", 33) + `":0}`},
		{"key_count", `,"provider_details":{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1,"g":1,"h":1,"i":1}`},
		{"long_string", `,"provider_details":{"value":"` + strings.Repeat("a", 129) + `"}`},
		{"control", `,"provider_details":{"value":"\u0001"}`},
		{"decimal", `,"provider_details":{"value":1.0}`},
		{"integer_range", `,"provider_details":{"value":2147483648}`},
		{"null", `,"provider_details":{"value":null}`},
		{"nested", `,"provider_details":{"value":{}}`},
		{"mixed", `,"provider_details":{"value":["ok",true]}`},
		{"list_length", `,"provider_details":{"value":[` + strings.Repeat(`"ok",`, 16) + `"ok"]}`},
		{"original_size", strings.Repeat(" ", 4096)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pe := placementTestError(t, "PLACEMENT_PROVIDER_REFUSED", `{"placement":"edge","provider_code":"BUDGET_EXCEEDED","retryable":false`+tc.detail+`}`)
			if _, err := DecodePlacementProviderRefusal(pe, "edge"); err == nil {
				t.Fatal("accepted invalid refusal")
			}
		})
	}
	for _, code := range []string{"BUDGET_EXCEEDED", "BUDGET_UNAVAILABLE"} {
		retry := code == "BUDGET_UNAVAILABLE"
		want := &PlacementProviderRefusalError{Placement: "edge", ProviderCode: code, Retryable: retry, ProviderDetails: map[string]any{"text": "safe", "count": int32(1), "flag": false, "options": []string{"one"}}}
		pe, err := EncodePlacementError(want)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(pe.Details)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodePlacementProviderRefusal(placementTestError(t, pe.Code, string(raw)), "edge")
		if err != nil || got.ProviderCode != code || got.Retryable != retry || len(got.ProviderDetails) != 4 {
			t.Fatalf("bounded refusal: %+v, %v", got, err)
		}
		if _, err := DecodePlacementProviderRefusal(pe, "edge"); err == nil {
			t.Fatal("map-only provider refusal gained authority")
		}
		want.ProviderDetails = map[string]any{"list_a": strings.Split(strings.Repeat(strings.Repeat("<", 128)+",", 15)+strings.Repeat("<", 128), ",")}
		if _, err := EncodePlacementError(want); err == nil {
			t.Fatal("encoded size cap was bypassed")
		}
	}
}

// TestPlacementProviderRefusalRejectsPluginOriginWithoutEvidence pins that the
// plugin-origin provenance marker grants no placement authority: only strictly
// validated wire evidence can accept a provider refusal.
func TestPlacementProviderRefusalRejectsPluginOriginWithoutEvidence(t *testing.T) {
	const details = `{"placement":"edge","provider_code":"BUDGET_EXCEEDED","retryable":false}`
	// Positive control: the same Code/Message/Details through the real wire path.
	validated := placementTestError(t, CodePlacementProviderRefused, details)
	if _, err := DecodePlacementProviderRefusal(validated, "edge"); err != nil {
		t.Fatalf("validated provider refusal was refused: %v", err)
	}
	// Negative control: identical input carrying only the plugin-origin marker.
	markerOnly := &transport.ProtocolError{Code: validated.Code, Message: validated.Message, Details: validated.Details}
	markerOnly.MarkReceivedFromPlugin()
	if _, err := DecodePlacementProviderRefusal(markerOnly, "edge"); err == nil {
		t.Fatal("plugin-origin marker granted placement-refusal authority without validated evidence")
	}
}

func TestPlacementOwnerMismatchEncoding(t *testing.T) {
	want := &PlacementOwnerMismatchError{Placement: "edge", TaskOwner: "task-owner"}
	pe, err := EncodePlacementError(want)
	if err != nil {
		t.Fatal(err)
	}
	_, providerCodePresent := pe.Details["provider_code"]
	if pe.Code != "PLACEMENT_TASK_OWNER_MISMATCH" || pe.Details["retryable"] != false || providerCodePresent {
		t.Fatalf("host refusal misattributed: %v", pe)
	}
	got, err := DecodePlacementResolutionError(pe, "edge")
	mismatch, ok := got.(*PlacementOwnerMismatchError)
	if err != nil || !ok || *mismatch != *want {
		t.Fatalf("host refusal round trip: %v, %v", got, err)
	}
	raw, _ := json.Marshal(pe.Details)
	if _, err := DecodePlacementProviderRefusal(placementTestError(t, pe.Code, string(raw)), "edge"); err == nil {
		t.Fatal("provider asserted host refusal")
	}
}

func TestPlacementWorkspaceExpiryEncoding(t *testing.T) {
	expected := PlacementTerminalReceiptParams{RunAdmission: executor.RunAdmission{RunID: "run", Placement: "edge", DispatchedAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}, AdmissionKey: "key", DedupNamespaceID: "namespace"}
	pe, err := EncodePlacementError(&WorkspaceAdmissionExpiredError{PlacementTerminalReceiptParams: expected})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(pe.Details)
	got, err := DecodeWorkspaceAdmissionExpired(placementTestError(t, pe.Code, string(raw)), expected)
	if err != nil || got.RunAdmission.RunID != "run" || got.ErrorCode() != "PLACEMENT_WORKSPACE_EXPIRED" || pe.Details["retryable"] != false {
		t.Fatalf("expiry round trip: %v, %v", got, err)
	}
	expected.RunAdmission.RunID = "other"
	if _, err := DecodeWorkspaceAdmissionExpired(placementTestError(t, pe.Code, string(raw)), expected); err == nil {
		t.Fatal("expiry accepted wrong run")
	}
}

func TestPlacementTerminalProviderCompletion(t *testing.T) {
	expected := PlacementTerminalReceiptParams{RunAdmission: executor.RunAdmission{RunID: "run", Placement: "edge", DispatchedAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}, AdmissionKey: "key", DedupNamespaceID: "namespace"}
	payload := json.RawMessage(`{"Kind":"complete","Result":{"success":true},"result_reference":null,"result_absence_reason":"provider_reported"}`)
	for _, tc := range []struct {
		name    string
		result  executor.ProviderResultClassification
		payload json.RawMessage
		valid   bool
	}{
		{"unspecified", "", payload, true},
		{"explicit_empty", executor.ProviderResultExplicitEmpty, payload, true},
		{"over_size", executor.ProviderResultOverSize, payload, true},
		{"unknown", "verified", payload, false},
		{"missing_marker", "", json.RawMessage(`{"Kind":"complete","Result":{"success":true},"result_reference":null}`), false},
		{"missing_null", "", json.RawMessage(`{"Kind":"complete","Result":{"success":true},"result_absence_reason":"provider_reported"}`), false},
		{"unsuccessful_complete", "", json.RawMessage(`{"Kind":"complete","Result":{"success":false},"result_reference":null,"result_absence_reason":"provider_reported"}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := executor.RunEvent{SchemaVersion: 1, RunID: "run", Attempt: 1, EventID: "event", Producer: "worker", Sequence: 1, LeaseGeneration: "generation", Kind: "terminal_outcome", Timestamp: expected.RunAdmission.DispatchedAt, EvidenceLevel: "observed", Durability: "required", Payload: tc.payload,
				Extensions: map[string]json.RawMessage{"future_field": json.RawMessage(`true`)}}
			result := PlacementTerminalReceiptResult{PlacementTerminalReceiptParams: expected, ReportedResult: tc.result, Receipt: &executor.EventReceipt{EventID: event.EventID, Sequence: event.Sequence, Accepted: true, Guarantee: "journaled", Event: &event}}
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodePlacementTerminalReceiptResult(raw, expected)
			if tc.valid {
				if err != nil || got.ReportedResult != tc.result || !got.Receipt.Accepted || string(got.Receipt.Event.Extensions["future_field"]) != "true" {
					t.Fatalf("settled report lost facts: %v", err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid provider completion")
			}
		})
	}
}
