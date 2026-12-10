package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/dispatchoptions"
	"wefthq.dev/weft/internal/plugin"
)

// TestSafeUploadFailureRendersPluginReasonCode pins the bounded rendering
// contract: a plugin code or host reason is rendered as reason=<code>, a
// non-conforming code is unclassified, and no provider message ever survives.
func TestSafeUploadFailureRendersPluginReasonCode(t *testing.T) {
	const secret = "secret-token-abc123"
	refusal := func(err error) bool {
		var pe *transport.ProtocolError
		return errors.As(err, &pe) && pe.ErrorKind() == dispatchoptions.ErrorKind && pe.Details["reason"] == dispatchoptions.Shape
	}
	frameTooLarge := func(err error) bool {
		var pe *transport.ProtocolError
		return errors.As(err, &pe) && pe.ErrorCode() == transport.ProtocolCodeFrameTooLarge
	}
	for _, tc := range []struct {
		name  string
		err   error
		want  string
		leak  string
		check func(error) bool
	}{
		{name: "conforming_plugin_code", err: &plugin.WorkspaceUploadError{Code: "workspace_upload_transient"}, want: "reason=workspace_upload_transient"},
		{name: "code_with_planted_url", err: &plugin.WorkspaceUploadError{Code: "https://user:pass@example.com/upload"}, want: "reason=unclassified"},
		{name: "code_with_planted_token", err: &plugin.WorkspaceUploadError{Code: "token=" + secret}, want: "reason=unclassified", leak: secret},
		{name: "message_with_secret_never_rendered", err: fmt.Errorf("plugin said %s: %w", secret, &plugin.WorkspaceUploadError{Code: "workspace_upload_refresh"}), want: "reason=workspace_upload_refresh", leak: secret},
		{name: "route_refused", err: &plugin.WorkspaceUploadError{Code: "route_refused"}, want: "reason=route_refused"},
		{name: "provider_unavailable", err: &plugin.WorkspaceUploadError{Code: "provider_unavailable"}, want: "reason=provider_unavailable"},
		{name: "transport_failed", err: &plugin.WorkspaceUploadError{Code: "transport_failed"}, want: "reason=transport_failed"},
		{name: "untyped_error", err: errors.New("injected upload " + secret), want: "reason=unclassified", leak: secret},
		{name: "refusal_unchanged", err: dispatchoptions.Refusal(dispatchoptions.Shape), check: refusal},
		{name: "frame_too_large_unchanged", err: &transport.ProtocolError{Code: transport.ProtocolCodeFrameTooLarge, Message: "oversized"}, check: frameTooLarge},
		{name: "cancel_unchanged", err: context.Canceled, check: func(err error) bool { return errors.Is(err, context.Canceled) }},
		{name: "deadline_unchanged", err: context.DeadlineExceeded, check: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := safeUploadFailure(tc.err)
			if got == nil {
				t.Fatal("safeUploadFailure returned nil")
			}
			if tc.leak != "" && strings.Contains(got.Error(), tc.leak) {
				t.Fatalf("safeUploadFailure leaked %q in %q", tc.leak, got.Error())
			}
			if tc.check != nil {
				if !tc.check(got) {
					t.Fatalf("safeUploadFailure(%v) = %v, failed unchanged-condition check", tc.err, got)
				}
				return
			}
			if got.Error() != tc.want {
				t.Fatalf("safeUploadFailure(%v) = %q, want %q", tc.err, got.Error(), tc.want)
			}
		})
	}
}
