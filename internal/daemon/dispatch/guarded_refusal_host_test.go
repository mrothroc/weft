package dispatch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// TestGuardedRefusalHostRendering feeds a provider's typed guarded-dispatch
// refusal through the same diagnostic path a lifecycle or enqueue error takes.
// The host must name the typed refusal, never the generic lifecycle capability
// lead or an INTERNAL_ERROR.
func TestGuardedRefusalHostRendering(t *testing.T) {
	completion := daemonproto.DispatchCompletionEvidenceRefusal{ErrorKind: daemonproto.ErrorKindCompletionEvidenceUnsupported, Engine: "codex"}
	completionPE, err := daemonproto.EncodeDispatchCompletionEvidenceRefusal(completion)
	if err != nil {
		t.Fatal(err)
	}
	mode := daemonproto.DispatchModeRefusal{ErrorKind: daemonproto.ErrorKindDispatchModeUnsupported, Rule: daemonproto.DispatchModeRule, Mode: daemonproto.DispatchModePush, SupportedModes: []string{daemonproto.DispatchModePoll}}
	modePE, err := daemonproto.EncodeDispatchModeRefusal(mode)
	if err != nil {
		t.Fatal(err)
	}
	c2PE := &transport.ProtocolError{Code: transport.ProtocolCodeInvalid, Message: "guarded push dispatch is unsupported", Details: map[string]any{"error_kind": daemonproto.ErrorKindDispatchModeUnsupported, "rule": daemonproto.DispatchModeRule}}

	for _, tc := range []struct {
		name    string
		pe      *transport.ProtocolError
		kind    string
		cause   []string
		next    []string
		details map[string]any
	}{
		{
			name: "completion-evidence", pe: completionPE, kind: daemonproto.ErrorKindCompletionEvidenceUnsupported,
			cause:   []string{"the selected engine codex lacks completion-evidence support"},
			next:    []string{"engine that supports completion evidence"},
			details: map[string]any{"error_kind": daemonproto.ErrorKindCompletionEvidenceUnsupported, "engine": "codex", "submission_outcome": "not_submitted"},
		},
		{
			name: "dispatch-mode", pe: modePE, kind: daemonproto.ErrorKindDispatchModeUnsupported,
			cause:   []string{"guarded push dispatch is unsupported by this provider"},
			next:    []string{"poll"},
			details: map[string]any{"error_kind": daemonproto.ErrorKindDispatchModeUnsupported, "mode": "push", "submission_outcome": "not_submitted"},
		},
		{
			name: "dispatch-mode-c2-body", pe: c2PE, kind: daemonproto.ErrorKindDispatchModeUnsupported,
			cause:   []string{"guarded dispatch is unsupported by this provider"},
			next:    []string{},
			details: map[string]any{"error_kind": daemonproto.ErrorKindDispatchModeUnsupported, "submission_outcome": "not_submitted"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The provider returns the refusal over the lifecycle or enqueue
			// contract; the host wraps it as a safe lifecycle diagnostic first.
			err := SafeLifecycleDiagnostic(tc.pe)
			d := DiagnoseAdhoc(DispatchOutcome{}, err)
			if d == nil {
				t.Fatal("typed refusal lost its diagnostic")
			}
			if d.ErrorKind != tc.kind || d.ErrorKind == "adhoc_dispatch_prepare_failed" {
				t.Fatalf("error_kind = %q, want %q (%+v)", d.ErrorKind, tc.kind, d)
			}
			rendered := err.Error() + " " + d.Cause
			if strings.Contains(rendered, "provider lifecycle capability unavailable") || strings.Contains(rendered, "INTERNAL_ERROR") {
				t.Fatalf("typed refusal rendered as a generic capability failure: %q", rendered)
			}
			for _, want := range tc.cause {
				if !strings.Contains(d.Cause, want) {
					t.Fatalf("cause %q lacks %q", d.Cause, want)
				}
			}
			for _, want := range tc.next {
				if !strings.Contains(d.NextStep, want) {
					t.Fatalf("next step %q lacks %q", d.NextStep, want)
				}
			}
			for key, want := range tc.details {
				got, ok := d.Details[key]
				if !ok {
					t.Fatalf("details missing %q: %+v", key, d.Details)
				}
				if key == "supported_modes" {
					continue
				}
				if got != want {
					t.Fatalf("details[%q] = %v, want %v", key, got, want)
				}
			}
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{`"error_kind":"` + tc.kind + `"`, `"submission_outcome":"not_submitted"`} {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("JSON %s lacks %s", raw, want)
				}
			}
			if tc.name != "dispatch-mode-c2-body" {
				want := `"` + map[string]string{
					"completion-evidence": "codex",
					"dispatch-mode":       "push",
				}[tc.name] + `"`
				if !strings.Contains(string(raw), want) {
					t.Fatalf("JSON %s lacks %s", raw, want)
				}
			}
		})
	}
}

// TestGuardedRefusalUnwrapsProviderWrapper proves the typed refusal survives an
// arbitrary provider error wrapper on the lifecycle path.
func TestGuardedRefusalUnwrapsProviderWrapper(t *testing.T) {
	pe, err := daemonproto.EncodeDispatchCompletionEvidenceRefusal(daemonproto.DispatchCompletionEvidenceRefusal{ErrorKind: daemonproto.ErrorKindCompletionEvidenceUnsupported, Engine: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	wrapped := newLifecycleDiagnostic(errors.Join(errors.New("provider context"), pe), "")
	d := DiagnoseAdhoc(DispatchOutcome{}, wrapped)
	if d == nil || d.ErrorKind != daemonproto.ErrorKindCompletionEvidenceUnsupported || d.Details["engine"] != "codex" {
		t.Fatalf("wrapped refusal lost: %+v", d)
	}
}

// validatedGuardedError rebuilds the exact original-wire evidence a guarded
// provider response carries, so the enqueue path can trust the typed refusal.
func validatedGuardedError(t *testing.T, pe *transport.ProtocolError) *transport.ProtocolError {
	t.Helper()
	raw, err := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "request", Error: pe})
	if err != nil {
		t.Fatal(err)
	}
	source := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
	source.CaptureResponseErrorWire(raw, "request")
	safe := &transport.ProtocolError{Code: source.Code, Message: "safe", Details: source.Details}
	source.CopyValidatedErrorEvidence(safe, func(original []byte, id string) bool {
		var r transport.Response
		return jsonstrict.Decode(original, &r) == nil && r.RequestID == id
	})
	if !safe.HasValidatedErrorEvidence() {
		t.Fatal("test fixture lost validated evidence")
	}
	return safe
}

// TestGuardedSubmissionFailureDecodesTypedRefusal proves the guarded enqueue
// path rejects on the provider's typed refusal, and only with original-wire
// evidence; a map-only copy stays unknown.
func TestGuardedSubmissionFailureDecodesTypedRefusal(t *testing.T) {
	pe, err := daemonproto.EncodeDispatchModeRefusal(daemonproto.DispatchModeRefusal{ErrorKind: daemonproto.ErrorKindDispatchModeUnsupported, Rule: daemonproto.DispatchModeRule, Mode: daemonproto.DispatchModePush, SupportedModes: []string{daemonproto.DispatchModePoll}})
	if err != nil {
		t.Fatal(err)
	}
	trusted := validatedGuardedError(t, pe)
	err = GuardedSubmissionFailure(trusted, hostproto.EnqueueParams{})
	var sub *SubmissionError
	if !errors.As(err, &sub) || sub.Disposition != SubmissionRejected {
		t.Fatalf("trusted typed refusal disposition = %+v, %v", sub, err)
	}
	if d := DiagnoseAdhoc(DispatchOutcome{}, err); d == nil || d.ErrorKind != daemonproto.ErrorKindDispatchModeUnsupported || d.Details["mode"] != daemonproto.DispatchModePush {
		t.Fatalf("typed enqueue refusal lost its diagnostic: %+v", d)
	}
	mapOnly := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
	err = GuardedSubmissionFailure(mapOnly, hostproto.EnqueueParams{})
	if !errors.As(err, &sub) || sub.Disposition != SubmissionUnknown {
		t.Fatalf("map-only typed refusal authorized rejection: %+v, %v", sub, err)
	}
}
