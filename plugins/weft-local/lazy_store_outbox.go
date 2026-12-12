package weftlocal

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

var _ storage.EscalationOutboxStore = (*lazyStore)(nil)

func (l *lazyStore) ListPendingEscalations(ctx context.Context, after string, limit int) ([]storage.PendingEscalation, error) {
	s, err := l.escalationOutboxRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListPendingEscalations(ctx, after, limit)
}

func (l *lazyStore) DeliverPendingEscalation(ctx context.Context, id string, deliver func(storage.PendingEscalation) error) error {
	s, err := l.escalationOutboxRead(ctx)
	if err != nil {
		return err
	}
	return s.DeliverPendingEscalation(ctx, id, deliver)
}

func (l *lazyStore) escalationOutboxRead(ctx context.Context) (storage.EscalationOutboxStore, error) {
	s, err := l.resolveRead(ctx)
	var absent *storeinit.AbsentReadRefusal
	if errors.As(err, &absent) {
		// The project inbox exists independently of the selected SDLC file.
		return storeinit.EmptyEscalationOutbox(), nil
	}
	if err != nil {
		return nil, err
	}
	view, ok := s.(storage.EscalationOutboxStore)
	if !ok {
		return nil, fmt.Errorf("resolved store lacks EscalationOutboxStore")
	}
	return view, nil
}
