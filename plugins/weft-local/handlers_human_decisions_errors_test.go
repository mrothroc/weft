package weftlocal

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestDecisionResultClassifiesWrappedErrors pins that decisionResult maps
// wrapped sentinels to their protocol codes. Storage wraps
// model.ErrServiceUnavailable with %w (storage.ReadTx), so an identity
// comparison would let those fall through as generic internal errors.
func TestDecisionResultClassifiesWrappedErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"deadline", fmt.Errorf("await: %w", context.DeadlineExceeded), "TIMEOUT"},
		{"canceled", fmt.Errorf("await: %w", context.Canceled), "CANCELLED"},
		{"unavailable", fmt.Errorf("store has no read-only transaction: %w", model.ErrServiceUnavailable), "FAILED_PRECONDITION"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decisionResult(nil, tc.err)
			var protocol *ProtocolError
			if !errors.As(err, &protocol) {
				t.Fatalf("decisionResult(%v) = %v, want a %s protocol error", tc.err, err, tc.code)
			}
			if protocol.Code != tc.code {
				t.Fatalf("decisionResult(%v) code = %q, want %q", tc.err, protocol.Code, tc.code)
			}
		})
	}
}
