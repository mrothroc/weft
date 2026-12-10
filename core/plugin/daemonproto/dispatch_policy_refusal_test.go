package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestDispatchPolicyRequiresOriginalEvidence(t *testing.T) {
	r := testLifecycleReceipt(t, "reopen")
	expected := DispatchAdmissionPolicyRefusal{ErrorKind: ErrorKindAdmissionPolicyRefused, Reason: "task_state_unavailable", Binding: r.Binding, Generation: "1", ClaimID: "claim", AcceptanceEffectID: "effect", RequestDigest: strings.Repeat("b", 64)}
	pe, e := EncodeDispatchAdmissionPolicyRefusal(expected)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := DecodeDispatchAdmissionPolicyRefusal(pe, expected); e == nil {
		t.Error("map-only policy error conferred definite rejection")
	}
	frame, e := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "request", Error: pe})
	if e != nil {
		t.Fatal(e)
	}
	for _, malformed := range []bool{false, true} {
		raw := frame
		if malformed {
			raw = []byte(strings.Replace(string(raw), `"error_kind":"dispatch_admission_policy_refused"`, `"error_kind":"unknown","error_kind":"dispatch_admission_policy_refused"`, 1))
		}
		copy := validatedLifecycleWireError(t, raw)
		_, e := DecodeDispatchAdmissionPolicyRefusal(copy, expected)
		if (e != nil) != malformed {
			t.Error("original-byte policy authority was misclassified")
		}
		if !malformed {
			changed := expected
			changed.ClaimID = "other"
			if _, e := DecodeDispatchAdmissionPolicyRefusal(copy, changed); e == nil {
				t.Error("mismatched policy echo admitted")
			}
			copy.Details["reason"] = "unknown"
			if _, e := DecodeDispatchAdmissionPolicyRefusal(copy, expected); e == nil {
				t.Error("changed authority retained policy proof")
			}
		}
	}
}

// Reuse the transport's original-response evidence path; a decoded map alone
// must never confer authority on any closed lifecycle error variant.
func validatedLifecycleWireError(t *testing.T, raw []byte) *transport.ProtocolError {
	t.Helper()
	var response transport.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	source := response.Error
	source.CaptureResponseErrorWire(raw, "request")
	safe := &transport.ProtocolError{Code: source.Code, Message: "safe", Details: source.Details}
	source.CopyValidatedErrorEvidence(safe, func(original []byte, id string) bool {
		var r transport.Response
		return jsonstrict.Decode(original, &r) == nil && r.RequestID == id
	})
	return safe
}
