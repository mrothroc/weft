package gate

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestClassifyUnavailability(t *testing.T) {
	for _, tt := range []struct {
		name      string
		inventory *EvaluationInventory
		err       error
		class     UnavailabilityClass
		reason    string
	}{
		{"catalog", &EvaluationInventory{GatesOwnerDeclares: true}, &EvaluationError{Reason: "provider_unavailable"}, UnavailabilityUnavailable, "provider_unavailable"},
		{"review", &EvaluationInventory{ReviewOwnerDeclares: true, HasReviewProvider: true}, &EvaluationError{Reason: "transport_failure"}, UnavailabilityUnavailable, "transport_failure"},
		{"both", &EvaluationInventory{GatesOwnerDeclares: true, ReviewOwnerDeclares: true}, &EvaluationError{Reason: "provider_error"}, UnavailabilityUnavailable, "provider_error"},
		{"absent", &EvaluationInventory{}, &EvaluationError{Reason: "provider_unavailable"}, UnavailabilityUnresolved, "provider_unavailable"},
		{"fallback", &EvaluationInventory{HasReviewProvider: true}, &EvaluationError{Reason: "transport_failure"}, UnavailabilityUnresolved, "transport_failure"},
		{"fallback_timeout", &EvaluationInventory{HasReviewProvider: true}, context.DeadlineExceeded, UnavailabilityUnresolved, "evaluation_deadline"},
		{"declared_timeout", &EvaluationInventory{ReviewOwnerDeclares: true}, context.DeadlineExceeded, UnavailabilityUnavailable, "evaluation_deadline"},
		{"legacy", nil, &EvaluationError{Reason: "provider_unavailable"}, UnavailabilityUnavailable, "provider_unavailable"},
		{"unknown_class", nil, &EvaluationError{Reason: "provider_unavailable", Class: "unknown"}, UnavailabilityUnavailable, "provider_unavailable"},
		{"wrapped", nil, fmt.Errorf("wrapped: %w", &EvaluationError{Reason: "provider_unavailable", Class: UnavailabilityUnresolved}), UnavailabilityUnresolved, "provider_unavailable"},
		{"invalid", &EvaluationInventory{}, &EvaluationError{Reason: "invalid_result"}, "", ""},
		{"ordinary", &EvaluationInventory{}, errors.New("timeout"), "", ""},
		{"cancel", &EvaluationInventory{}, context.Canceled, "", ""},
		{"nil", &EvaluationInventory{}, nil, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, r := ClassifyUnavailability(context.Background(), tt.err, tt.inventory)
			if c != tt.class || r != tt.reason {
				t.Fatalf("got %q/%q want %q/%q", c, r, tt.class, tt.reason)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c, r := ClassifyUnavailability(ctx, &EvaluationError{Reason: "provider_unavailable", Class: UnavailabilityUnresolved}, nil); c != "" || r != "" {
		t.Fatalf("cancelled: %s/%s", c, r)
	}
}

func TestResolveUnavailablePolicy(t *testing.T) {
	for _, class := range []UnavailabilityClass{UnavailabilityUnresolved, UnavailabilityUnavailable, "", "unknown"} {
		for _, policy := range []string{"", "pass", "fail", "escalate", OnUnavailableAllowIfUnresolved, "unknown"} {
			got, err := ResolveUnavailablePolicy(policy, class)
			if policy == "unknown" {
				if err == nil {
					t.Fatal("accepted unknown policy")
				}
				continue
			}
			want := policy
			if want == "" {
				want = "escalate"
			}
			if policy == OnUnavailableAllowIfUnresolved {
				want = "escalate"
				if class == UnavailabilityUnresolved {
					want = "pass"
				}
			}
			if err != nil || got != want {
				t.Fatalf("%s/%s: %q %v want %s", policy, class, got, err, want)
			}
		}
	}
}

func TestUnavailabilityAnnotationPreservesCause(t *testing.T) {
	cause := errors.New("transport failed")
	original := &EvaluationError{Reason: "transport_failure", Err: cause}
	class, reason := ClassifyUnavailability(context.Background(), original, &EvaluationInventory{})
	wrapped := fmt.Errorf("adapter: %w", &EvaluationError{Reason: reason, Class: class, Err: original})
	if !errors.Is(wrapped, cause) {
		t.Fatal("cause lost")
	}
	var got *EvaluationError
	if !errors.As(wrapped, &got) || got.Class != UnavailabilityUnresolved {
		t.Fatal("annotation lost")
	}
	if c, r := ClassifyUnavailability(context.Background(), wrapped, nil); c != class || r != reason {
		t.Fatalf("round trip %s/%s", c, r)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if c, r := ClassifyUnavailability(ctx, wrapped, nil); c != "" || r != "" {
		t.Fatal("parent deadline waived")
	}
}
