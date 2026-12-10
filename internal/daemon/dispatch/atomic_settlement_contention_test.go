package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

// nativeBusy returns a real SQLITE_BUSY from the driver: a second connection
// with no busy timeout asks for the write lock another connection holds.
func nativeBusy(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	holder.SetMaxOpenConns(1)
	if _, err = holder.Exec("CREATE TABLE x (v INTEGER)"); err != nil {
		t.Fatal(err)
	}
	conn, err := holder.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()
	waiter, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiter.Close() }()
	_, busy := waiter.Exec("BEGIN IMMEDIATE")
	if !sqliteguard.IsContention(busy) {
		t.Fatalf("fixture did not produce native contention: %v", busy)
	}
	return busy
}

// contendedResolver answers the atomic escalation resolution with fault for
// its first faults calls, then settles through the real store.
type contendedResolver struct {
	*escalation.Store
	fault  error
	faults int
}

func (r *contendedResolver) ResolveEscalationAndAcknowledge(ctx context.Context, id, answer, actor string, ack func(context.Context, *sql.Tx) error) (*escalation.Escalation, error) {
	if r.faults != 0 {
		if r.faults > 0 {
			r.faults--
		}
		return nil, r.fault
	}
	return r.Store.ResolveEscalationAndAcknowledge(ctx, id, answer, actor, ack)
}

// Write contention at the atomic escalation resolution is transient: it must
// stay a retryable busy refusal for the same admission key, never the operator
// recovery refusal, because no recovery-required state exists.
func TestAtomicSettlementContentionIsRetryableNotRecovery(t *testing.T) {
	t.Cleanup(SetDispatchCleanupGraceForTest(time.Second))
	busy := nativeBusy(t)
	t.Run("transient", func(t *testing.T) {
		s, r, es, esc := atomicServiceFixture(t)
		s.deps.EscalationProvider = &contendedResolver{Store: es, fault: busy, faults: 1}
		if err := s.journalEffect(t.Context(), r, "resolve", nil); err != nil {
			t.Fatalf("one contended resolution was not retried under the effect lock: %v (recovery=%t)", err, errors.Is(err, ErrOccurrenceNeedsRecovery))
		}
		got, err := es.GetEscalation(t.Context(), esc.ID)
		if err != nil || got.ResolvedAt == nil {
			t.Fatalf("escalation not resolved after the contended attempt: %+v %v", got, err)
		}
		v, err := s.journal().ReadSubmission(t.Context(), r)
		if err != nil || v.Effects["resolve"].State != "ack" {
			t.Fatalf("resolution not acknowledged: %+v %v", v.Effects, err)
		}
	})
	t.Run("persistent", func(t *testing.T) {
		s, r, es, esc := atomicServiceFixture(t)
		s.deps.EscalationProvider = &contendedResolver{Store: es, fault: busy, faults: -1}
		err := s.journalEffect(t.Context(), r, "resolve", nil)
		if !errors.Is(err, admissionstore.ErrEffectBusy) || errors.Is(err, ErrOccurrenceNeedsRecovery) {
			t.Fatalf("contention past the cleanup grace must be the typed busy refusal, got %v (recovery=%t)", err, errors.Is(err, ErrOccurrenceNeedsRecovery))
		}
		got, e := es.GetEscalation(t.Context(), esc.ID)
		if e != nil || got.ResolvedAt != nil {
			t.Fatalf("contended attempt resolved the escalation: %+v %v", got, e)
		}
		// The same key settles once the contention clears.
		s.deps.EscalationProvider = es
		if err := s.journalEffect(t.Context(), r, "resolve", nil); err != nil {
			t.Fatalf("same-key retry after contention: %v", err)
		}
	})
	t.Run("grace_expires_between_contended_attempts", func(t *testing.T) {
		// The interleaving behind the persistent case's intermittent failure:
		// the backoff after a contended attempt wins its race with the cleanup
		// grace, and the grace expires before the next attempt reaches the
		// occurrence lock, which then reports the bare context error.
		s, r, es, _ := atomicServiceFixture(t)
		s.deps.EscalationProvider = &contendedResolver{Store: es, fault: busy, faults: -1}
		grace := make(chan struct{})
		ctx := execproc.WithTimeoutSource(t.Context(), func(d time.Duration) <-chan struct{} {
			if d == dispatchCleanupGrace {
				return grace
			}
			return make(chan struct{})
		})
		backoffs := 0
		s.effectBackoff = func(wait context.Context) bool {
			backoffs++
			close(grace)
			<-wait.Done()
			return true
		}
		err := s.journalEffect(ctx, r, "resolve", nil)
		if backoffs != 1 {
			t.Fatalf("instrument failure: backoffs=%d, want the grace placed after exactly one contended attempt", backoffs)
		}
		if !errors.Is(err, admissionstore.ErrEffectBusy) || errors.Is(err, ErrOccurrenceNeedsRecovery) {
			t.Fatalf("a grace expiry that cut a contention wait must be the typed busy refusal, got %v (recovery=%t)", err, errors.Is(err, ErrOccurrenceNeedsRecovery))
		}
	})
	t.Run("non_transient", func(t *testing.T) {
		s, r, es, _ := atomicServiceFixture(t)
		s.deps.EscalationProvider = &contendedResolver{Store: es, fault: errors.New("fixture resolver failure"), faults: -1}
		if err := s.journalEffect(t.Context(), r, "resolve", nil); !errors.Is(err, ErrOccurrenceNeedsRecovery) || errors.Is(err, admissionstore.ErrEffectBusy) {
			t.Fatalf("a non-transient resolution failure must keep the recovery refusal, got %v", err)
		}
	})
}
