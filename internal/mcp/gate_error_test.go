package mcp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/mcp"
)

func TestIsTransientGateError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"deadline", fmt.Errorf("lookup: %w", context.DeadlineExceeded), true},
		{"network timeout", &url.Error{Op: "Post", URL: "https://review.test", Err: &net.DNSError{IsTimeout: true}}, true},
		{"io timeout text", errors.New("read: i/o timeout"), true},
		{"connection refused", errors.New("connect: connection refused"), true},
		{"dial tcp", errors.New("dial tcp: network unavailable"), true},
		{"EOF", io.EOF, true},
		{"wrapped EOF", fmt.Errorf("lookup: %w", io.EOF), true},
		{"unexpected EOF", io.ErrUnexpectedEOF, true},
		{"auth", fmt.Errorf("session: %w", auth.ErrUnauthenticated), false},
		{"unauthorized", apperrors.ErrUnauthorized, false},
		{"not found", apperrors.ErrNotFound, false},
		{"unconfigured", apperrors.ErrServiceUnavailable, false},
		{"canceled", context.Canceled, false},
		{"validation", errors.New("invalid dependency filter"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := mcp.IsTransientGateError(tt.err); got != tt.want {
				t.Fatalf("IsTransientGateError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestIsTransientGateError_HTTP5xxCanonicalPhrasing locks the per-code
// canonical-phrase form of isGateHTTP5xx. Every real-world 5xx surface the
// host recognizes — the generic code prefixes plus each code's canonical
// reason phrase — must still classify as transient, and nonsense code/phrase
// cross-products must not.
func TestIsTransientGateError_HTTP5xxCanonicalPhrasing(t *testing.T) {
	transient := []string{
		"review service returned HTTP 503 Service Unavailable",
		"http 500",
		"http 502 bad gateway",
		"http 504",
		"status 500",
		"status 502",
		"status 503",
		"status 504",
		"statuscode 503",
		"server error: 500",
		"500 internal server error",
		"502 bad gateway",
		"503 service unavailable",
		"504 gateway timeout",
	}
	for _, msg := range transient {
		t.Run("transient/"+msg, func(t *testing.T) {
			if !mcp.IsTransientGateError(errors.New(msg)) {
				t.Fatalf("IsTransientGateError(%q) = false, want true", msg)
			}
		})
	}

	notTransient := []string{
		"500 bad gateway",
		"502 internal server error",
		"503 internal server error",
		"504 service unavailable",
		"status 400 bad request",
		"401 unauthorized",
		"404 not found",
	}
	for _, msg := range notTransient {
		t.Run("permanent/"+msg, func(t *testing.T) {
			if mcp.IsTransientGateError(errors.New(msg)) {
				t.Fatalf("IsTransientGateError(%q) = true, want false", msg)
			}
		})
	}
}
