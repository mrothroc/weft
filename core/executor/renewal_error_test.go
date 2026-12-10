package executor

import (
	"errors"
	"fmt"
	"testing"
)

func TestRenewalTransientRequiresExactBindingAndNarrowFacts(t *testing.T) {
	binding := LeaseBinding{ExecutionID: "execution", Lease: LeaseRef{Token: "private-grant", Generation: "1"}}
	for _, fault := range []string{"valid", "generation", "category", "phase", "definite_loss"} {
		t.Run(fault, func(t *testing.T) {
			attempt := &RenewalTransientError{Binding: binding, Category: "deadline_exceeded", Phase: "renewal_update"}
			switch fault {
			case "generation":
				attempt.Binding.Lease.Generation = "2"
			case "category":
				attempt.Category = "permission_denied"
			case "phase":
				attempt.Phase = "progress"
			case "definite_loss":
				attempt.Err = &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossNotFound}}
			}
			if got := IsRenewalTransient(attempt, binding); got != (fault == "valid") {
				t.Fatalf("transient classification %s=%v", fault, got)
			}
		})
	}
}

func TestNilRenewalErrorsHaveNoAuthorityFacts(t *testing.T) {
	var transient *RenewalTransientError
	var loss *LeaseLostError
	for name, value := range map[string]error{"transient": transient, "loss": loss} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if panicValue := recover(); panicValue != nil {
					t.Errorf("nil fact classification panicked: %v", panicValue)
				}
			}()
			wrapped := fmt.Errorf("absent error: %w", value)
			if errors.Is(wrapped, ErrLeaseLost) {
				t.Error("absent error claimed lease loss")
			}
			if IsRenewalTransient(wrapped, LeaseBinding{}) {
				t.Error("absent error claimed transient facts")
			}
		})
	}
	t.Run("zero facts", func(t *testing.T) {
		if ValidRenewalTransient(transient.RenewalTransientCategory(), transient.RenewalTransientPhase()) || !transient.RenewalTransientBinding().Equal(LeaseBinding{}) {
			t.Error("nil attempt supplied nonzero or valid retry facts")
		}
	})
}
