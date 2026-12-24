package daemonproto

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestAdhocClaimRefusalCodec(t *testing.T) {
	for _, reason := range []string{
		RefusalKindClaimedByOther,
		RefusalKindStatusNotClaimable,
	} {
		got, err := DecodeAdhocClaimRefusalReason(reason)
		if err != nil || got != reason {
			t.Fatalf("DecodeAdhocClaimRefusalReason(%q) = %q, %v", reason, got, err)
		}
		cause := errors.New("claim refused")
		typed, err := NewAdhocClaimRefusalError(reason, cause)
		if err != nil || typed.ReasonCode() != reason || typed.Error() != cause.Error() || !errors.Is(typed, cause) {
			t.Fatalf("typed refusal = %+v, %v", typed, err)
		}
		pe, err := EncodeAdhocClaimRefusal(reason, typed.Error())
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeAdhocClaimRefusal(pe)
		if err != nil || decoded.Reason != reason || decoded.Message != cause.Error() {
			t.Fatalf("DecodeAdhocClaimRefusal(%+v) = %+v, %v", pe, decoded, err)
		}
	}

	for _, reason := range []string{"", "other", "assignee_conflict"} {
		if _, err := DecodeAdhocClaimRefusalReason(reason); err == nil {
			t.Fatalf("accepted unknown reason %q", reason)
		}
		if _, err := EncodeAdhocClaimRefusal(reason, "refused"); err == nil {
			t.Fatalf("encoded unknown reason %q", reason)
		}
		if _, err := NewAdhocClaimRefusalError(reason, errors.New("refused")); err == nil {
			t.Fatalf("typed unknown reason %q", reason)
		}
	}
	if _, err := NewAdhocClaimRefusalError(RefusalKindClaimedByOther, nil); err == nil {
		t.Fatal("typed refusal accepted nil cause")
	}

	reasonOnly := &transport.ProtocolError{
		Code:    transport.ProtocolCodeConflict,
		Message: "provider refused",
		Details: map[string]any{DeclineReasonDetailKey: RefusalKindClaimedByOther},
	}
	decoded, err := DecodeAdhocClaimRefusal(reasonOnly)
	if err != nil || decoded.Reason != RefusalKindClaimedByOther || decoded.Message != "provider refused" {
		t.Fatalf("reason-only refusal = %+v, %v", decoded, err)
	}
	untyped := &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "provider refused"}
	if _, err := DecodeAdhocClaimRefusal(untyped); err == nil {
		t.Fatal("untyped refusal decoded as a claim refusal")
	}
}
