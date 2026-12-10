package app

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
)

type atomicEscalationProbe struct{ calls int }

func (*atomicEscalationProbe) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return nil, nil
}
func (*atomicEscalationProbe) ResolveEscalation(context.Context, string, string, string) (*escalation.Escalation, error) {
	panic("legacy resolution must not be used")
}
func (p *atomicEscalationProbe) DatabasePath(context.Context) (string, error) {
	p.calls++
	return "private-path", nil
}
func (p *atomicEscalationProbe) ResolveEscalationAndAcknowledge(context.Context, string, string, string, func(context.Context, *sql.Tx) error) (*escalation.Escalation, error) {
	p.calls++
	return &escalation.Escalation{}, nil
}

func TestAtomicEscalationGuardPreservesPortAndRestartLatch(t *testing.T) {
	probe := &atomicEscalationProbe{}
	blocked := errors.New("binding changed")
	var refusal error
	guard := &guardedEscalations{provider: probe, check: func(string) error { return refusal }}
	port, ok := any(guard).(escalation.AtomicResolver)
	if !ok {
		t.Fatal("daemon guard dropped atomic settlement capability")
	}
	if _, err := port.DatabasePath(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := port.ResolveEscalationAndAcknowledge(t.Context(), "id", "answer", "actor", func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	refusal = blocked
	if _, err := port.DatabasePath(t.Context()); !errors.Is(err, blocked) {
		t.Fatal("database lookup masked restart latch", err)
	}
	if _, err := port.ResolveEscalationAndAcknowledge(t.Context(), "id", "answer", "actor", nil); !errors.Is(err, blocked) {
		t.Fatal("atomic resolution masked restart latch", err)
	}
	if probe.calls != 2 {
		t.Fatal("restart latch reached atomic provider")
	}
}
