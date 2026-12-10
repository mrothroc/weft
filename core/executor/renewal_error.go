package executor

import "errors"

// RenewalTransientError is an unconfirmed attempt, never an authority grant or
// loss. Only a worker with a prior confirmed deadline can retry it. Binding is
// private protocol identity; printable diagnostics omit the bearer and cause.
type RenewalTransientError struct {
	Binding  LeaseBinding
	Category string
	Phase    string
	Err      error
}

func (e *RenewalTransientError) Error() string {
	if e == nil {
		return "renewal transient error (nil)"
	}
	return "renewal attempt transient: " + e.Category + " (" + e.Phase + ")"
}
func (e *RenewalTransientError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func (e *RenewalTransientError) RenewalTransientCategory() string {
	if e == nil {
		return ""
	}
	return e.Category
}
func (e *RenewalTransientError) RenewalTransientPhase() string {
	if e == nil {
		return ""
	}
	return e.Phase
}
func (e *RenewalTransientError) RenewalTransientBinding() LeaseBinding {
	if e == nil {
		return LeaseBinding{}
	}
	return e.Binding
}

// RenewalTransientFacts permits providers to wrap errors without losing the
// neutral classification. Driver error codes remain entirely provider-owned.
type RenewalTransientFacts interface {
	error
	RenewalTransientCategory() string
	RenewalTransientPhase() string
	RenewalTransientBinding() LeaseBinding
}

func ValidRenewalTransient(category, phase string) bool {
	switch category {
	case "deadline_exceeded", "context_canceled", "store_busy":
	default:
		return false
	}
	switch phase {
	case "renewal_update", "authority_read", "task_owner_read", "renewal_rebind":
		return true
	default:
		return false
	}
}
func IsRenewalTransient(err error, binding LeaseBinding) bool {
	if errors.Is(err, ErrLeaseLost) {
		return false
	}
	var attempt RenewalTransientFacts
	return errors.As(err, &attempt) && attempt.RenewalTransientBinding().Equal(binding) && ValidRenewalTransient(attempt.RenewalTransientCategory(), attempt.RenewalTransientPhase())
}
