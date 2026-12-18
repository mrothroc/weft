package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	coretransport "wefthq.dev/weft/core/plugin/transport"
)

// TestHostSynthesisedErrorsAreNotPluginOrigin proves the marker is provenance
// owned by the stdio reader: every host-built error must report false.
func TestHostSynthesisedErrorsAreNotPluginOrigin(t *testing.T) {
	bounded, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	recovery := &RecoverableTransport{config: RecoveryConfig{RequestTimeout: time.Second}}
	timeout, ok := requestError(context.Background(), bounded, context.DeadlineExceeded, recovery.config.RequestTimeout, false).(*ProtocolError)
	if !ok || timeout.Code != "TIMEOUT" {
		t.Fatalf("recovery did not synthesise a timeout ProtocolError: %v", timeout)
	}
	var missing *missingCapabilityError
	if !errors.As(noActiveComponentProvider("workspace"), &missing) {
		t.Fatal("expected a missing-capability refusal")
	}
	for name, pe := range map[string]*ProtocolError{
		"recovery_timeout":       timeout,
		"plugin_crashed":         {Code: ProtocolCodePluginCrashed, Message: "plugin process exited"},
		"frame_too_large":        frameSizeProtocolError(&coretransport.FrameSizeError{Limit: 1, Observed: 2}, "response"),
		"capability_unavailable": missing.protocol,
		"bare":                   {},
	} {
		t.Run(name, func(t *testing.T) {
			if pe.ReceivedFromPlugin() {
				t.Fatal("host-synthesised error claimed plugin origin")
			}
		})
	}
}

// TestSanitizedCopyPreservesPluginOrigin proves the host ingress sanitizer keeps
// the reader's provenance even when the error cannot earn validated evidence
// (the real cloud provider omits the optional details object).
func TestSanitizedCopyPreservesPluginOrigin(t *testing.T) {
	raw := []byte(`{"type":"response","request_id":"r","error":{"code":"workspace_too_large","message":"private-key private-value"}}`)
	var response Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	response.Error.MarkReceivedFromPlugin()
	response.Error.CaptureResponseErrorWire(raw, "r")
	safe := sanitizeProtocolError(newSecretValueRedactor(nil), response.Error)
	if !safe.ReceivedFromPlugin() {
		t.Fatal("sanitized copy lost plugin provenance")
	}
	if safe.HasValidatedErrorEvidence() {
		t.Fatal("details-less plugin error gained validated evidence")
	}
}
