package executor

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrInvalidRunBinding identifies unresolved or inconsistent run identity.
// It grants neither execution nor reporting authority.
var ErrInvalidRunBinding = errors.New("invalid run binding")

// RunAdmission contains facts minted by dispatch before acquisition.
// It has no attempt or grant. Its zero value is unresolved. DispatchedAt stays
// zero during preparation and is stamped once at the first submission request.
type RunAdmission struct {
	// RunID is opaque, minted once per admission key and reused on lookup.
	RunID string `json:"run_id"`
	// DispatchedAt is the first submission request's UTC time, not run-start.
	// Zero means that no submission has been requested yet.
	DispatchedAt time.Time `json:"dispatched_at"`
	// Placement is the resolved placement; empty is unresolved.
	Placement string `json:"placement"`
	// PredecessorRunID names an authoritative preceding run when known.
	// Empty means no predecessor is known; it is never inferred from correlation.
	PredecessorRunID string `json:"predecessor_run_id,omitempty"`
}

// Validate checks admission shape, not authority. Prepared admissions may have
// zero DispatchedAt; a supplied timestamp must be UTC. No identifier is derived.
func (r RunAdmission) Validate() error {
	if strings.TrimSpace(r.RunID) == "" {
		return fmt.Errorf("%w: missing run id", ErrInvalidRunBinding)
	}
	if strings.TrimSpace(r.Placement) == "" {
		return fmt.Errorf("%w: missing placement", ErrInvalidRunBinding)
	}
	if r.PredecessorRunID == r.RunID {
		return fmt.Errorf("%w: self predecessor", ErrInvalidRunBinding)
	}
	if _, offset := r.DispatchedAt.Zone(); !r.DispatchedAt.IsZero() && offset != 0 {
		return fmt.Errorf("%w: dispatch time must be UTC", ErrInvalidRunBinding)
	}
	return nil
}

// Validate checks the complete binding's structure, not owner or liveness.
// Error text never includes the bearer token. A zero or partial binding refuses.
func (r RunBinding) Validate() error {
	if err := (RunAdmission{RunID: r.RunID, Placement: r.Placement, DispatchedAt: r.DispatchedAt, PredecessorRunID: r.PredecessorRunID}).Validate(); err != nil {
		return err
	}
	if r.Attempt == 0 {
		return fmt.Errorf("%w: missing acquisition attempt", ErrInvalidRunBinding)
	}
	if r.DispatchedAt.IsZero() {
		return fmt.Errorf("%w: missing dispatch time", ErrInvalidRunBinding)
	}
	if strings.TrimSpace(r.Lease.Token) == "" || strings.TrimSpace(r.Lease.Generation) == "" {
		return fmt.Errorf("%w: incomplete grant reference", ErrInvalidRunBinding)
	}
	return nil
}

// ValidateRunBindingForLease checks a lease's resolved Run and exact grant
// equality. It does not authenticate the owner or replace provider fencing.
func ValidateRunBindingForLease(lease TaskLease) error {
	if err := lease.Run.Validate(); err != nil {
		return err
	}
	if lease.Run.Lease != (LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}) {
		return fmt.Errorf("%w: run and lease references differ", ErrInvalidRunBinding)
	}
	return nil
}
