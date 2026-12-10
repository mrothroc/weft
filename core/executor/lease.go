package executor

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// LeaseRef identifies an acquisition. Generation is opaque to the host;
// only the provider evaluates ownership. Token is a bearer value, never log data.
type LeaseRef struct {
	Token      string `json:"lease_token"`
	Generation string `json:"lease_generation"`
}

// LeaseLossReason describes why execution authority can no longer be used.
type LeaseLossReason string

const (
	LeaseLossOwnerMismatch      LeaseLossReason = "owner_mismatch"
	LeaseLossExpired            LeaseLossReason = "expired"
	LeaseLossNotFound           LeaseLossReason = "not_found"
	LeaseLossRenewalRefused     LeaseLossReason = "renewal_refused"
	LeaseLossRenewalUnavailable LeaseLossReason = "renewal_unavailable"
	LeaseLossHeartbeatRefused   LeaseLossReason = "heartbeat_refused"
	LeaseLossCancelled          LeaseLossReason = "cancelled"
)

// LeaseLoss is an authenticated execution notification, not a public log DTO.
// Its reference must be redacted before publication outside the worker protocol.
type LeaseLoss struct {
	ExecutionID string          `json:"execution_id"`
	TaskID      string          `json:"task_id"`
	Lease       LeaseRef        `json:"lease"`
	Reason      LeaseLossReason `json:"reason"`
	ObservedAt  time.Time       `json:"observed_at"`
}

var ErrLeaseLost = errors.New("lease lost")

// LeaseLostError retains the refusal cause without exposing bearer values in
// its printable diagnostic. A loss never authorizes a fallback terminal report.
type LeaseLostError struct {
	Loss LeaseLoss
	Err  error
}

func (e *LeaseLostError) Error() string {
	if e == nil {
		return "lease loss error (nil)"
	}
	return fmt.Sprintf("lease lost: %s (execution %s, task %s)", e.Loss.Reason, e.Loss.ExecutionID, e.Loss.TaskID)
}

func (e *LeaseLostError) Unwrap() error {
	// A typed-nil loss carries no cause; allow standard error-chain traversal.
	if e == nil {
		return nil
	}
	return e.Err
}
func (e *LeaseLostError) Is(target error) bool { return e != nil && target == ErrLeaseLost }

// LeaseBinding is immutable execution correlation carried to bound adapters.
// ExecutionID is not an ownership fence and cannot replace Lease.Generation.
type LeaseBinding struct {
	// Run preserves the validated run-to-grant binding through execution and
	// detached reporting contexts. Its Lease must equal this binding's Lease.
	// Zero is unresolved and confers no execution or sink-write authority.
	Run         RunBinding `json:"run_binding"`
	ExecutionID string     `json:"execution_id"`
	TaskID      string     `json:"task_id"`
	Lease       LeaseRef   `json:"lease"`
}

// Equal compares all execution correlation fields using run identity's time semantics.
func (b LeaseBinding) Equal(o LeaseBinding) bool {
	return b.Run.Equal(o.Run) && b.ExecutionID == o.ExecutionID && b.TaskID == o.TaskID && b.Lease.Token == o.Lease.Token && b.Lease.Generation == o.Lease.Generation
}

// Canonical returns the only form suitable for map keys or representation equality:
// DispatchedAt is UTC with its monotonic clock stripped; use Equal for identity comparisons.
func (b LeaseBinding) Canonical() LeaseBinding {
	b.Run.DispatchedAt = b.Run.DispatchedAt.Round(0).UTC()
	return b
}

type leaseBindingKey struct{}

// WithLeaseBinding carries identity through detached reporting contexts too.
func WithLeaseBinding(ctx context.Context, binding LeaseBinding) context.Context {
	return context.WithValue(ctx, leaseBindingKey{}, binding)
}

// LeaseBindingFromContext distinguishes missing identity from a captured one.
func LeaseBindingFromContext(ctx context.Context) (LeaseBinding, bool) {
	if ctx == nil {
		return LeaseBinding{}, false
	}
	binding, ok := ctx.Value(leaseBindingKey{}).(LeaseBinding)
	return binding, ok
}

// leaseLossCause preserves report/recovery wrappers that carry a loss. For an
// interrupted call without its own classification, inspect the cancellation
// cause rather than flattening it to context.Canceled.
func leaseLossCause(ctx context.Context, err error) error {
	if errors.Is(err, ErrLeaseLost) {
		return err
	}
	if loss := LeaseLossFromContext(ctx); loss != nil {
		return loss
	}
	return nil
}

// LeaseLossGuard lets detached runtime cleanup consult its original execution.
// It contains no provider capabilities and cannot grant new ownership.
type LeaseLossGuard interface{ LossError() error }
type leaseGuardKey struct{}

func WithLeaseLossGuard(ctx context.Context, guard LeaseLossGuard) context.Context {
	return context.WithValue(ctx, leaseGuardKey{}, guard)
}
func LeaseLossFromContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if guard, ok := ctx.Value(leaseGuardKey{}).(LeaseLossGuard); ok {
		if loss := guard.LossError(); loss != nil {
			return loss
		}
	}
	if err := context.Cause(ctx); errors.Is(err, ErrLeaseLost) {
		return err
	}
	return nil
}
