package cli

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// TestAdhocIssuerAuthorityKindRendering pins the CLI's issuer-context mapper for
// the authority-path kinds: both keep their kind and carry the WEFT authority
// remedy instead of collapsing to adhoc_issuer_context_unavailable.
func TestAdhocIssuerAuthorityKindRendering(t *testing.T) {
	cases := []struct {
		kind, code, wantMessage string
	}{
		{"adhoc_issuer_authority_absent", "NOT_FOUND", "WEFT_ADHOC_AUTHORITY_ROOT"},
		{"adhoc_issuer_authority_unsafe", "CONFLICT", "not a private owner-only directory or a regular file"},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			public := safeIssuerContextError(daemonproto.ErrorWithKind("CONFLICT", "incoming", tc.kind))
			if public.ErrorKind() != tc.kind {
				t.Fatalf("kind = %q, want %q", public.ErrorKind(), tc.kind)
			}
			if public.ErrorCode() != tc.code {
				t.Fatalf("code = %q, want %q", public.ErrorCode(), tc.code)
			}
			if !strings.Contains(public.Message, tc.wantMessage) {
				t.Fatalf("message %q does not contain %q", public.Message, tc.wantMessage)
			}
		})
	}
}
