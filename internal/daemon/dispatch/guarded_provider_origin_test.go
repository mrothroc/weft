package dispatch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// TestGuardedSubmissionFailureRejectsPluginOriginWithoutEvidence pins that the
// plugin-origin provenance marker grants no submission authority: only strictly
// validated wire evidence can close a rejection.
func TestGuardedSubmissionFailureRejectsPluginOriginWithoutEvidence(t *testing.T) {
	const code = transport.ProtocolCodeInvalid
	const message = "provider refused"
	details := map[string]any{"reason": "refused"}

	// Positive control: the same Code/Message/Details carrying validated wire
	// evidence through the real capture-then-copy path yields a closed rejection.
	validated := validatedProtocolError(t, code, message, details)
	err := GuardedSubmissionFailure(validated, hostproto.EnqueueParams{})
	var accepted *SubmissionError
	if !errors.As(err, &accepted) || accepted.Disposition != SubmissionRejected {
		t.Fatalf("validated refusal was not closed: %v", err)
	}

	// Negative control: identical input carrying only the plugin-origin marker.
	markerOnly := &transport.ProtocolError{Code: code, Message: message, Details: details}
	markerOnly.MarkReceivedFromPlugin()
	err = GuardedSubmissionFailure(markerOnly, hostproto.EnqueueParams{})
	var refused *SubmissionError
	if !errors.As(err, &refused) || refused.Disposition != SubmissionUnknown {
		t.Fatalf("plugin-origin marker granted rejection authority: %v", err)
	}
}

// validatedProtocolError builds a ProtocolError with validated wire evidence the
// way the host ingress sanitizer does: capture the original response frame,
// then copy the evidence under a strict envelope validator.
func validatedProtocolError(t *testing.T, code, message string, details map[string]any) *transport.ProtocolError {
	t.Helper()
	raw, err := json.Marshal(transport.Response{
		Type:      transport.TypeResponse,
		RequestID: "request",
		Error:     &transport.ProtocolError{Code: code, Message: message, Details: details},
	})
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	source := response.Error
	source.CaptureResponseErrorWire(raw, "request")
	validated := &transport.ProtocolError{Code: source.Code, Message: source.Message, Details: source.Details}
	source.CopyValidatedErrorEvidence(validated, func(raw []byte, id string) bool {
		var decoded transport.Response
		if json.Unmarshal(raw, &decoded) != nil {
			return false
		}
		return decoded.Type == transport.TypeResponse && id == "request" && decoded.RequestID == "request" &&
			decoded.Error != nil && strings.TrimSpace(decoded.Error.Code) != "" &&
			strings.TrimSpace(decoded.Error.Message) != "" && decoded.Error.Details != nil
	})
	if !validated.HasValidatedErrorEvidence() {
		t.Fatal("positive control did not earn validated evidence")
	}
	return validated
}
