package weftlocal

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.EscalationOutboxStore = (*lazyStore)(nil)

func (l *lazyStore) escalationOutbox() (storage.EscalationOutboxStore, error) {
	s, err := l.resolve()
	if err != nil {
		return nil, err
	}
	outbox, ok := s.(storage.EscalationOutboxStore)
	if !ok {
		return nil, fmt.Errorf("resolved store lacks escalation outbox: %w", model.ErrInvalid)
	}
	return outbox, nil
}

func (l *lazyStore) ListPendingEscalations(ctx context.Context, after string, limit int) ([]storage.PendingEscalation, error) {
	s, err := l.escalationOutboxRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListPendingEscalations(ctx, after, limit)
}

func (l *lazyStore) DeliverPendingEscalation(ctx context.Context, id string, deliver func(storage.PendingEscalation) error) error {
	s, err := l.escalationOutbox()
	if err != nil {
		return err
	}
	return s.DeliverPendingEscalation(ctx, id, deliver)
}

func (l *lazyStore) escalationOutboxRead(ctx context.Context) (storage.EscalationOutboxStore, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	view, ok := s.(storage.EscalationOutboxStore)
	if !ok {
		return nil, fmt.Errorf("resolved store lacks EscalationOutboxStore")
	}
	return view, nil
}
