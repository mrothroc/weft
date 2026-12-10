package sqlite

import (
	"context"
	"errors"
	"log/slog"

	"wefthq.dev/weft/core/executor"
)

// RenewalStoreCategory classifies causes, never printable driver messages.
// SQLite-specific codes stay in this provider; core receives only neutral facts.
func RenewalStoreCategory(err error) string {
	var coded interface{ Code() int }
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.As(err, &coded) && (coded.Code()&255 == 5 || coded.Code()&255 == 6):
		return "store_busy"
	default:
		return ""
	}
}

// NormalizeStoreTransientCause joins a canceled request context onto a
// SQLITE_INTERRUPT driver error so RenewalStoreCategory can see the
// cancellation. SQLite transaction BEGIN can return SQLITE_INTERRUPT without
// wrapping the canceled context; preserving that cause stops an abandoned
// in-flight operation from fabricating a different loss. An interrupt on a live
// context, or any other driver error, still fails closed. One owner for the
// join; renewal and loss both call it.
func NormalizeStoreTransientCause(ctx context.Context, err error) error {
	var interrupted interface{ Code() int }
	if ctx.Err() != nil && errors.As(err, &interrupted) && interrupted.Code()&255 == 9 {
		return errors.Join(err, ctx.Err())
	}
	return err
}
func (l *SQLiteTaskLeaser) renewalCheckFailure(ctx context.Context, ref executor.LeaseRef, err error) error {
	var identity *RunIdentityRequiredError
	if errors.As(err, &identity) {
		return err
	}
	return l.renewalStoreFailure(ctx, ref, "authority_read", err)
}
func (l *SQLiteTaskLeaser) renewalStoreFailure(ctx context.Context, ref executor.LeaseRef, phase string, err error) error {
	err = NormalizeStoreTransientCause(ctx, err)

	if category := RenewalStoreCategory(err); category != "" {
		binding, _ := executor.LeaseBindingFromContext(ctx)
		binding.Lease = ref
		return &executor.RenewalTransientError{Binding: binding, Category: category, Phase: phase, Err: err}
	}
	return l.leaseRefusal(ctx, ref, executor.LeaseLossRenewalUnavailable, err)
}

// queueStorageFailure retains the cause for in-process callers while logging
// only the phase and category. Driver messages and grant bearers are not logged.
func (l *SQLiteTaskLeaser) queueStorageFailure(phase string, err error) error {
	category := "storage_error"
	var coded interface{ Code() int }
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		category = "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		category = "context_canceled"
	case errors.As(err, &coded) && (coded.Code()&255 == 5 || coded.Code()&255 == 6):
		category = "sqlite_busy"
	case errors.As(err, &coded) && coded.Code()&255 == 9:
		category = "sqlite_interrupt"
	}
	logger := l.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("lease storage unavailable", "phase", phase, "cause", category)
	return &queueStorageError{phase: phase, cause: err}
}

// Printable errors, like logs, omit driver text; callers can unwrap the cause.
type queueStorageError struct {
	phase string
	cause error
}

func (e *queueStorageError) Error() string {
	if e == nil {
		return "queue storage error (nil)"
	}
	return e.phase + ": storage unavailable"
}
func (e *queueStorageError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}
