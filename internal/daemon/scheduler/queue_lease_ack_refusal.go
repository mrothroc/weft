package scheduler

import "fmt"

// RenewalAckBound identifies the acknowledgment constraint a provider violated.
type RenewalAckBound string

const (
	RenewalAckNonFiniteExpiry RenewalAckBound = "non_finite_expiry"
	RenewalAckNotAdvancing    RenewalAckBound = "not_advancing"
	RenewalAckPastHorizon     RenewalAckBound = "past_horizon"
	RenewalAckPastAttemptCap  RenewalAckBound = "past_attempt_cap"
	RenewalAckLate            RenewalAckBound = "late"
)

// RenewalAckRefusal diagnoses a rejected reply without changing lease-loss
// handling. It remains discoverable with errors.As through the loss error and
// the attempt context's cancellation cause. Limit identifies a late timing check.
type RenewalAckRefusal struct {
	Bound RenewalAckBound
	Limit string
}

func (e *RenewalAckRefusal) Error() string {
	var detail string
	switch e.Bound {
	case RenewalAckNonFiniteExpiry:
		detail = "expiry must be nonzero and have finite usable validity"
	case RenewalAckNotAdvancing:
		detail = "expiry must be strictly after the confirmed expiry"
	case RenewalAckPastHorizon:
		detail = "expiry exceeds requested horizon plus tolerance; provider clock may be ahead of the host; scheduler renewal requires the shared-clock precondition"
	case RenewalAckPastAttemptCap:
		detail = "expiry exceeds the fixed attempt cap"
	case RenewalAckLate:
		detail = "host completion or acceptance is missing or at/after " + e.Limit + "; cannot recover confirmed authority"
	}
	return fmt.Sprintf("renewal acknowledgment refused (%s): %s", e.Bound, detail)
}
