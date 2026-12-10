package workergates

import (
	"context"
	"errors"
	"testing"
	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
)

func TestReasonScopedAdapter(t *testing.T) {
	for _, tc := range []struct {
		name, gate, code, reason string
		review, claims           bool
		class                    coregate.UnavailabilityClass
	}{
		{"catalog", "check", "UNKNOWN_GATE", "provider_unavailable", false, false, coregate.UnavailabilityUnavailable},
		{"review", "check", "TIMEOUT", "evaluation_deadline", true, true, coregate.UnavailabilityUnavailable},
		{"fallback", "absent", "TIMEOUT", "evaluation_deadline", true, false, coregate.UnavailabilityUnresolved},
		{"no_provider", "absent", "", "provider_unavailable", false, false, coregate.UnavailabilityUnresolved},
		{"malformed", "check", "INVALID_PARAMS", "", false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &catalogTransport{err: &plugin.ProtocolError{Code: tc.code}}
			var review *catalogTransport
			if tc.review {
				review = tr
			}
			_, err := catalogAdapter(t, tr, review, tc.claims).RunGates(context.Background(), []string{tc.gate}, coregate.StageOutput{Data: map[string]any{}})
			class, reason := coregate.ClassifyUnavailability(context.Background(), err, nil)
			if class != tc.class || reason != tc.reason {
				t.Fatalf("%v: %s/%s want %s/%s", err, class, reason, tc.class, tc.reason)
			}
			if reason != "" {
				var annotated *coregate.EvaluationError
				if !errors.As(err, &annotated) || annotated.Class != tc.class {
					t.Fatalf("missing annotation: %v", err)
				}
			}
		})
	}
}
