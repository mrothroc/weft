package plugin

import (
	"strings"
	"testing"
)

func TestAdhocIssuerMissingEnrollmentGuidance(t *testing.T) {
	failure := IssuerContextFailure("adhoc_issuer_context_missing")
	if failure.ErrorKind() != "adhoc_issuer_context_missing" || !strings.Contains(failure.Message, "weft adhoc enroll") || strings.Contains(failure.Message, "prior intentional") {
		t.Fatal("missing issuer guidance does not name the preferred enrollment path")
	}
}

// TestAdhocIssuerAuthorityFailureGuidance pins the inspection mapper's handling
// of the authority-path kinds. Without explicit cases both silently become
// adhoc_issuer_context_unavailable and lose the authority-root remedy.
func TestAdhocIssuerAuthorityFailureGuidance(t *testing.T) {
	cases := []struct {
		kind        string
		code        string
		wantMessage string
	}{
		{"adhoc_issuer_authority_absent", "NOT_FOUND", "WEFT_ADHOC_AUTHORITY_ROOT"},
		{"adhoc_issuer_authority_unsafe", "CONFLICT", "not a private owner-only directory or a regular file"},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			failure := IssuerContextFailure(tc.kind)
			if failure.ErrorKind() != tc.kind {
				t.Fatalf("kind = %q, want %q", failure.ErrorKind(), tc.kind)
			}
			if failure.ErrorKind() == "adhoc_issuer_context_unavailable" {
				t.Fatal("authority kind collapsed to adhoc_issuer_context_unavailable")
			}
			if failure.ErrorCode() != tc.code {
				t.Fatalf("code = %q, want %q", failure.ErrorCode(), tc.code)
			}
			if !strings.Contains(failure.Message, tc.wantMessage) {
				t.Fatalf("message %q does not contain %q", failure.Message, tc.wantMessage)
			}
		})
	}
}
