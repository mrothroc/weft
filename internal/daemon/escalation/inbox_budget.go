package escalation

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
)

const (
	InboxStore       = "daemon.db/decision_inbox"
	InboxBudgetLimit = 2 * time.Second
)

type inboxBudgetKey struct{}
type inboxBudget struct {
	cutoff         time.Time
	expiredAtEntry bool
}

var errAcquisitionCutoff = errors.New("inbox acquisition budget exhausted")

// WithInboxBudget reserves response time once. The monotonic cutoff survives
// detached terminal work even when the transport's cancellation does not.
func WithInboxBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	now := time.Now()
	b, ok := ctx.Value(inboxBudgetKey{}).(inboxBudget)
	if !ok {
		b.cutoff = now.Add(InboxBudgetLimit)
	}
	if d, has := ctx.Deadline(); has && (!ok || d.Before(b.cutoff)) {
		// A decoded wire deadline can lack a monotonic component. Sample its
		// allowance once and keep all remaining-budget measurements monotonic.
		remaining := time.Until(d)
		if !ok {
			b.expiredAtEntry = remaining <= 0
			remaining = inboxAllowance(remaining)
		}
		if candidate := now.Add(remaining); candidate.Before(b.cutoff) {
			b.cutoff = candidate
		}
	}
	ctx = context.WithValue(ctx, inboxBudgetKey{}, b)
	return context.WithDeadlineCause(ctx, b.cutoff, errAcquisitionCutoff)
}

func inboxAllowance(remaining time.Duration) time.Duration {
	return min(InboxBudgetLimit, remaining-min(100*time.Millisecond, max(0, remaining/4)))
}

// InboxBudgetCutoff identifies only callers participating in inbox acquisition.
func InboxBudgetCutoff(ctx context.Context) (time.Time, bool) {
	b, ok := ctx.Value(inboxBudgetKey{}).(inboxBudget)
	return b.cutoff, ok
}

type DecisionInboxBusyError struct {
	Store             string
	RemainingBudgetMS int64
	cause             error
}

func (e *DecisionInboxBusyError) Error() string {
	return fmt.Sprintf("decision inbox busy (%s, %d ms remaining)", e.Store, e.RemainingBudgetMS)
}
func (e *DecisionInboxBusyError) Unwrap() error { return e.cause }

// InboxAcquisitionError classifies only acquisition failures. Callers set
// waited only for an observed contended reservation, never a timed-out query.
func InboxAcquisitionError(ctx context.Context, store string, err error, waited bool) error {
	b, ok := ctx.Value(inboxBudgetKey{}).(inboxBudget)
	if !ok || err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	var busy *DecisionInboxBusyError
	var maintenance *sqliteguard.MaintenanceError
	if errors.As(err, &busy) || errors.As(err, &maintenance) {
		return err
	}
	var reservation *sqliteguard.ReservationContentionError
	if !sqliteguard.IsContention(err) && !errors.As(err, &reservation) &&
		!(errors.Is(err, context.DeadlineExceeded) && (b.expiredAtEntry || waited && errors.Is(context.Cause(ctx), errAcquisitionCutoff))) {
		return err
	}
	return &DecisionInboxBusyError{Store: store, RemainingBudgetMS: max(0, time.Until(b.cutoff).Milliseconds()), cause: err}
}

// AcquireInboxLock avoids leaving a lock-taking goroutine behind on expiry.
func AcquireInboxLock(ctx context.Context, mu *sync.Mutex) error {
	waited := false
	for {
		if err := ctx.Err(); err != nil {
			return InboxAcquisitionError(ctx, InboxStore, err, waited)
		}
		if mu.TryLock() {
			return nil
		}
		waited = true
		waitInboxRetry(ctx)
	}
}

func waitInboxRetry(ctx context.Context) {
	delay := 10 * time.Millisecond
	if cutoff, ok := InboxBudgetCutoff(ctx); ok {
		delay = min(delay, time.Until(cutoff))
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// PinInboxConnection reserves the caller's single-connection store. Only the
// connection-local timeout uses owner observation privileges. Release must
// run after cursors and transactions close, before returning the pin.
func PinInboxConnection(ctx context.Context, db *sql.DB, store string) (*sql.Conn, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, InboxAcquisitionError(ctx, store, err, false)
	}
	stats := db.Stats()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, InboxAcquisitionError(ctx, store, err, stats.InUse == 1 && db.Stats().WaitCount > stats.WaitCount)
	}
	local := sqliteguard.OwnerReadContext(ctx)
	var previous int
	if err = conn.QueryRowContext(local, "PRAGMA busy_timeout").Scan(&previous); err != nil {
		_ = conn.Close()
		return nil, nil, InboxAcquisitionError(ctx, store, err, false)
	}
	discard := func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }
	if previous != 0 {
		if _, err = conn.ExecContext(local, "PRAGMA busy_timeout=0"); err != nil {
			discard()
			_ = conn.Close()
			return nil, nil, InboxAcquisitionError(ctx, store, err, false)
		}
	}
	return conn, func() {
		if previous != 0 {
			restore, cancel := context.WithTimeout(context.WithoutCancel(local), time.Second)
			defer cancel()
			if _, err := conn.ExecContext(restore, fmt.Sprintf("PRAGMA busy_timeout=%d", previous)); err != nil {
				discard()
			}
		}
		_ = conn.Close()
	}, nil
}

func (s *Store) inboxConn(parent context.Context) (context.Context, *sql.Conn, func(), error) {
	// Standalone NewStore callers without an RPC budget keep the original
	// connection policy. OpenInbox connections already have zero native wait.
	_, bounded := parent.Deadline()
	_, marked := InboxBudgetCutoff(parent)
	ctx, cancel := WithInboxBudget(parent)
	if !bounded && !marked {
		stats := s.db.Stats()
		conn, err := s.db.Conn(ctx)
		if err != nil {
			cancel()
			return nil, nil, nil, InboxAcquisitionError(ctx, InboxStore, err, stats.InUse == 1 && s.db.Stats().WaitCount > stats.WaitCount)
		}
		return ctx, conn, func() { _ = conn.Close(); cancel() }, nil
	}
	conn, release, err := PinInboxConnection(ctx, s.db, InboxStore)
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	return ctx, conn, func() { release(); cancel() }, nil
}

// withInboxCreateWriter waits out competing daemon initialization on the
// existing pin. The SDLC caller may already own its delivery writer. Only
// BEGIN can retry: neither the delivery callback nor its insert is replayable.
func withInboxCreateWriter(ctx context.Context, conn *sql.Conn, insert func() error) (err error) {
	cutoff, _ := InboxBudgetCutoff(ctx)
	var lastBusy error
	acquisitionError := func(cause error) error {
		// The driver can return only the context error on the last attempt.
		if lastBusy != nil && errors.Is(cause, context.DeadlineExceeded) {
			cause = errors.Join(cause, lastBusy)
		}
		return InboxAcquisitionError(ctx, InboxStore, cause, false)
	}
	checkBudget := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Until(cutoff) <= 0 {
			return context.DeadlineExceeded
		}
		return nil
	}
	discard := func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }
	for {
		if err = checkBudget(); err != nil {
			return acquisitionError(err)
		}
		_, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		if err == nil {
			break
		}
		if !sqliteguard.IsContention(err) {
			// A cancellation racing native BEGIN can hide its result.
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				discard()
			}
			return acquisitionError(err)
		}
		lastBusy = err
		waitInboxRetry(ctx)
	}

	committed := false
	defer func() {
		if committed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if _, rollbackErr := conn.ExecContext(cleanup, "ROLLBACK"); rollbackErr != nil {
			discard()
			err = fmt.Errorf("inbox writer rollback unconfirmed after %v: %w", err, rollbackErr)
		}
	}()
	if err = checkBudget(); err != nil {
		return acquisitionError(err)
	}
	if err = CheckMaintenanceWriter(ctx, conn); err != nil {
		return acquisitionError(err)
	}
	if err = checkBudget(); err != nil {
		return acquisitionError(err)
	}
	if err = insert(); err != nil {
		return fmt.Errorf("inserting escalation: %w", err)
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("committing escalation: %w", err)
	}
	committed = true
	return nil
}
