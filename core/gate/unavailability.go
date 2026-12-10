package gate

import (
	"context"
	"errors"
	"fmt"
)

// UnavailabilityClass describes inventory membership independently of failure reason.
type UnavailabilityClass string

const (
	UnavailabilityUnresolved       UnavailabilityClass = "unresolved"
	UnavailabilityUnavailable      UnavailabilityClass = "unavailable"
	OnUnavailableAllowIfUnresolved                     = "allow_if_unresolved"
)

// EvaluationInventory is a complete snapshot of the active owners' declarations.
// Provider presence alone does not declare a gate, including fallback routing.
type EvaluationInventory struct {
	GatesOwnerDeclares  bool
	ReviewOwnerDeclares bool
	HasReviewProvider   bool
}

// ClassifyUnavailability preserves evaluation eligibility and reasons. A nil
// inventory consumes an annotation, defaulting conservatively to unavailable.
func ClassifyUnavailability(ctx context.Context, err error, inventory *EvaluationInventory) (UnavailabilityClass, string) {
	reason := ClassifyEvaluationError(ctx, err)
	if reason == "" {
		return "", ""
	}
	if inventory != nil {
		if inventory.GatesOwnerDeclares || inventory.ReviewOwnerDeclares {
			return UnavailabilityUnavailable, reason
		}
		return UnavailabilityUnresolved, reason
	}
	var evaluation *EvaluationError
	if errors.As(err, &evaluation) && evaluation != nil && evaluation.Class == UnavailabilityUnresolved {
		return UnavailabilityUnresolved, reason
	}
	return UnavailabilityUnavailable, reason
}

// ResolveUnavailablePolicy returns the effective action; the conditional policy
// requires affirmative unresolved classification, never merely missing facts.
func ResolveUnavailablePolicy(policy string, class UnavailabilityClass) (string, error) {
	switch policy {
	case "":
		return "escalate", nil
	case "pass", "fail", "escalate":
		return policy, nil
	case OnUnavailableAllowIfUnresolved:
		if class == UnavailabilityUnresolved {
			return "pass", nil
		}
		return "escalate", nil
	default:
		return "", fmt.Errorf("invalid unavailable policy %q", policy)
	}
}
