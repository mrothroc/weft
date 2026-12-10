package fleetssh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// SessionAdmission mirrors the pool store's committed per-session admission.
// The pool store imports this package, so the spellings live here and the
// store's conversion test pins them to its schema.
type SessionAdmission string

const (
	AdmissionOpen     SessionAdmission = "open"
	AdmissionDraining SessionAdmission = "draining"
	AdmissionFenced   SessionAdmission = "fenced"
)

// CommittedSession is the store's committed view of one live channel's session.
// Known is false when no session row matches the binding.
type CommittedSession struct {
	Binding           SessionBinding
	Known             bool
	EnrollmentRevoked bool
	Admission         SessionAdmission
}

// EnrollmentSource reads committed state only. It never observes an
// uncommitted enrollment mutation.
type EnrollmentSource interface {
	CommittedSessions(ctx context.Context, live []SessionBinding) ([]CommittedSession, error)
}

// LiveChannels is implemented by the coordinator that owns live channels.
// Live returns a snapshot. Cancel is idempotent and non-blocking: it cancels
// the channel's context and parks its enrollment, without waiting for drain.
type LiveChannels interface {
	Live() []SessionBinding
	Cancel(SessionBinding, error)
}

// ReconcileEnrollments cancels every live channel whose committed session may
// no longer hold one, and returns the cancelled bindings in live order. Open and
// draining sessions keep their channel: a rotated session that still holds a
// live grant drains in the store and must renew and settle on that channel.
// A failed or incomplete committed read cancels nothing; the store fence still
// refuses that session's next lease or renewal.
func ReconcileEnrollments(ctx context.Context, source EnrollmentSource, live LiveChannels) ([]SessionBinding, error) {
	bindings := live.Live()
	if len(bindings) == 0 {
		return nil, nil
	}
	committed, err := source.CommittedSessions(ctx, bindings)
	if err != nil {
		return nil, &reconcileError{cause: causeReadFailed, err: fmt.Errorf("read committed fleet sessions: %w", err)}
	}
	byBinding := make(map[SessionBinding]CommittedSession, len(committed))
	for _, c := range committed {
		byBinding[c.Binding] = c
	}
	causes := make([]error, len(bindings))
	for i, b := range bindings {
		c, ok := byBinding[b]
		if !ok {
			return nil, &reconcileError{cause: causeIncomplete, err: fmt.Errorf("committed fleet sessions omit live session %s", b.Instance)}
		}
		causes[i] = cancelCause(c)
	}
	var cancelled []SessionBinding
	for i, b := range bindings {
		if causes[i] != nil {
			live.Cancel(b, causes[i])
			cancelled = append(cancelled, b)
		}
	}
	return cancelled, nil
}

// reconcileWarning is the message of the WARN record a failed reconcile emits.
const reconcileWarning = "fleet enrollment reconcile failed; live channels are not being checked against committed admission"

// Cause classes of a failed reconcile. They are assigned where the failure is
// detected, never parsed from error text.
const (
	causeReadFailed = "read_failed"
	causeIncomplete = "incomplete"
)

type reconcileError struct {
	cause string
	err   error
}

func (e *reconcileError) Error() string { return e.err.Error() }
func (e *reconcileError) Unwrap() error { return e.err }

// warnReconcileFailure makes a failed reconcile visible. Failing closed is
// safe, because the store still fences the next lease or renewal, but a
// persistently failing read leaves the watch blind. A failure caused by ctx
// ending is shutdown, not blindness, and is not reported.
func warnReconcileFailure(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	cause := causeReadFailed
	var classified *reconcileError
	if errors.As(err, &classified) {
		cause = classified.cause
	}
	slog.Warn(reconcileWarning, "cause", cause, "error", err)
}

func cancelCause(c CommittedSession) error {
	switch {
	case c.EnrollmentRevoked:
		return refusalCode(codeEnrollmentRevoked)
	case !c.Known:
		return refusalCode(codeEnrollmentChanged)
	case c.Admission == AdmissionOpen || c.Admission == AdmissionDraining:
		return nil
	default:
		return refusalCode(codeEnrollmentChanged)
	}
}

// WatchEnrollments reconciles on each wake and at least once per interval
// until ctx ends. The wake is the prompt path after a committed mutation; the
// interval is the durable backstop for a wake that never arrives. A closed
// wake channel stops the wake path only. A failed reconcile is retried on the
// next wake or tick, and each failed attempt is logged at WARN with its cause
// class.
func WatchEnrollments(ctx context.Context, source EnrollmentSource, live LiveChannels, wake <-chan struct{}, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("fleet enrollment watch requires a positive poll interval")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, open := <-wake:
			if !open {
				// A closed wake source sends no more wakes; selecting on it
				// again would spin. The interval remains the backstop.
				wake = nil
				continue
			}
		case <-ticker.C:
		}
		if _, err := ReconcileEnrollments(ctx, source, live); err != nil {
			warnReconcileFailure(ctx, err)
		}
	}
}
