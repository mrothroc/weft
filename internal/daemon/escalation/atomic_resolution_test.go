package escalation

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type atomicResolutionPort interface {
	ResolveEscalationAndAcknowledge(context.Context, string, string, string, func(context.Context, *sql.Tx) error) (*Escalation, error)
	DatabasePath(context.Context) (string, error)
}

func atomicPort(t *testing.T, p any) atomicResolutionPort {
	t.Helper()
	port, ok := p.(atomicResolutionPort)
	if !ok {
		t.Fatal("missing atomic escalation settlement port")
	}
	return port
}

func TestAtomicResolutionRollbackAndExactRetry(t *testing.T) {
	s := newTestStore(t)
	p := atomicPort(t, s)
	e, err := s.CreateEscalation(t.Context(), &Escalation{TaskID: "task", Question: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("ack unavailable")
	_, err = p.ResolveEscalationAndAcknowledge(t.Context(), e.ID, "answer", "actor", func(ctx context.Context, tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, "UPDATE decision_inbox SET question='borrowed write' WHERE id=?", e.ID); e != nil {
			return e
		}
		return cause
	})
	if !errors.Is(err, cause) {
		t.Fatal("callback failure lost", err)
	}
	got, err := s.GetEscalation(t.Context(), e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ResolvedAt != nil || got.Answer != "" || got.Question != "pending" {
		t.Fatal("resolution or borrowed write escaped rollback")
	}
	acks := 0
	ack := func(ctx context.Context, tx *sql.Tx) error {
		acks++
		_, e := tx.ExecContext(ctx, "UPDATE decision_inbox SET question='ack committed' WHERE id=?", e.ID)
		return e
	}
	first, err := p.ResolveEscalationAndAcknowledge(t.Context(), e.ID, "answer", "actor", ack)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.ResolveEscalationAndAcknowledge(t.Context(), e.ID, "answer", "actor", ack)
	if err != nil {
		t.Fatal("exact atomic retry failed", err)
	}
	if first.ResolvedAt == nil || second.ResolvedAt == nil || !first.ResolvedAt.Equal(*second.ResolvedAt) || acks != 2 {
		t.Fatal("retry rewrote resolution or skipped ack verification")
	}
	if _, err = p.ResolveEscalationAndAcknowledge(t.Context(), e.ID, "different", "actor", func(context.Context, *sql.Tx) error { t.Error("conflicting resolution reached ack"); return nil }); err == nil {
		t.Fatal("conflicting resolution overwrote history")
	}
	if _, err = p.ResolveEscalationAndAcknowledge(t.Context(), e.ID, "answer", "actor", nil); err == nil {
		t.Fatal("nil ack admitted separate resolution")
	}
}

func TestAtomicResolutionLazyStoreStaysColdAndClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "daemon.db")
	lazy := NewLazyStore(path)
	p := atomicPort(t, lazy)
	if _, err := p.ResolveEscalationAndAcknowledge(t.Context(), "missing", "answer", "actor", func(context.Context, *sql.Tx) error { t.Error("absent store called ack"); return nil }); !errors.Is(err, ErrNotFound) {
		t.Fatal("cold resolution did not refuse missing escalation", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cold atomic resolver created storage", err)
	}
	if err := lazy.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DatabasePath(t.Context()); !errors.Is(err, ErrStoreClosed) {
		t.Fatal("closed atomic resolver reopened", err)
	}
}

func TestAtomicResolutionReportsPhysicalDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	p := atomicPort(t, s)
	actual, err := p.DatabasePath(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	one, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	two, err := os.Stat(actual)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(one, two) {
		t.Fatal("resolver returned another database")
	}
}
