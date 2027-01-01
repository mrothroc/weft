package dispatch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestAdhocClaimRefusalNamesClaimState(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reason     string
		cause      []string
		next       []string
		providerPE *transport.ProtocolError
	}{
		{
			name:   "claimed-by-other",
			reason: "claimed_by_other",
			cause:  []string{"claimed by another actor"},
			next:   []string{"weft tasks get", "weft tasks release"},
			providerPE: &transport.ProtocolError{
				Code:    daemonproto.CodeInvalidParams,
				Message: `task task-1 is already claimed by "other-actor": conflict`,
				Details: map[string]any{"error_kind": "claimed_by_other"},
			},
		},
		{
			name:   "status-not-claimable",
			reason: "status_not_claimable",
			cause:  []string{"status is not claimable"},
			next:   []string{"weft tasks get", "weft tasks update", "--status"},
			providerPE: &transport.ProtocolError{
				Code:    daemonproto.CodeInvalidParams,
				Message: `cannot claim task in status "blocked" under its process: invalid`,
				Details: map[string]any{"error_kind": "status_not_claimable"},
			},
		},
		{
			name:   "reason-only-provider-error",
			reason: "claimed_by_other",
			cause:  []string{"claimed by another actor"},
			next:   []string{"weft tasks get", "weft tasks release"},
			providerPE: &transport.ProtocolError{
				Code:    transport.ProtocolCodeConflict,
				Message: `task task-1 is already claimed by "other-actor": conflict`,
				Details: map[string]any{"reason": "claimed_by_other"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := DiagnoseAdhoc(DispatchOutcome{Placement: "adhoc", TaskID: "task-1"}, tc.providerPE)
			if d == nil {
				t.Fatal("claim refusal produced no diagnostic")
			}
			if d.ErrorKind != tc.reason {
				t.Fatalf("error_kind = %q, want %q (%+v)", d.ErrorKind, tc.reason, d)
			}
			if d.Cause == guidance["adhoc_dispatch_prepare_failed"].Cause ||
				d.Cause == guidance["adhoc_dispatch_provider_refused"].Cause {
				t.Fatalf("claim refusal kept generic cause: %+v", d)
			}
			for _, want := range tc.cause {
				if !strings.Contains(strings.ToLower(d.Cause), want) {
					t.Errorf("cause %q lacks %q", d.Cause, want)
				}
			}
			for _, want := range tc.next {
				if !strings.Contains(d.NextStep, want) {
					t.Errorf("next step %q lacks %q", d.NextStep, want)
				}
			}
		})
	}

	t.Run("untyped-keeps-generic", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
			kind string
		}{
			{"plain", errors.New("provider refused without a typed reason"), "adhoc_dispatch_prepare_failed"},
			{"protocol", &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "provider refused"}, "adhoc_dispatch_provider_refused"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := DiagnoseAdhoc(DispatchOutcome{Placement: "adhoc", TaskID: "task-1"}, tc.err)
				if d == nil || d.ErrorKind != tc.kind {
					t.Fatalf("untyped refusal diagnostic = %+v", d)
				}
				if d.Cause != guidance[tc.kind].Cause || d.NextStep != guidance[tc.kind].NextStep {
					t.Fatalf("untyped refusal changed generic guidance: %+v", d)
				}
			})
		}
	})
}

func TestAdhocClaimRefusalKeepsProviderRedaction(t *testing.T) {
	const marker = "SECRET_PROVIDER_DETAIL_7b2f"
	untrusted := &transport.ProtocolError{
		Code:    transport.ProtocolCodeConflict,
		Message: "provider leaked " + marker,
		Details: map[string]any{"private": marker},
	}
	redacted := daemonproto.RedactAdhocProviderError(untrusted)
	var pe *transport.ProtocolError
	if !errors.As(redacted, &pe) || pe.ErrorKind() != "adhoc_reference_provider_unavailable" {
		t.Fatalf("redacted provider error = %+v (%v)", redacted, redacted)
	}
	raw, err := json.Marshal(pe)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(redacted.Error(), marker) || strings.Contains(string(raw), marker) {
		t.Fatalf("provider details leaked through redaction: %s", raw)
	}
}
