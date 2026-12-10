package receiptprovider

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
)

// Escalations retains fixture reads and effect probes while settling through
// the real store and the journal's borrowed transaction on the supplied file.
// Source.ResolveEscalation is an observation/fault hook, never the durable write.
type Escalations struct {
	Source  escalation.EscalationProvider
	Path    string
	mu      sync.Mutex
	pending map[string]escalation.Escalation
}

func (e *Escalations) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
	rows, err := e.Source.ListPendingEscalations(ctx)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pending == nil {
		e.pending = map[string]escalation.Escalation{}
	}
	for _, row := range rows {
		if row != nil {
			e.pending[row.ID] = *row
		}
	}
	return rows, nil
}
func (e *Escalations) ResolveEscalation(ctx context.Context, id, answer, actor string) (*escalation.Escalation, error) {
	return e.Source.ResolveEscalation(ctx, id, answer, actor)
}
func (e *Escalations) DatabasePath(context.Context) (string, error) { return e.Path, nil }
func (e *Escalations) ResolveEscalationAndAcknowledge(ctx context.Context, id, answer, actor string, ack func(context.Context, *sql.Tx) error) (*escalation.Escalation, error) {
	store, err := escalation.NewStore(e.Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = store.Close() }()
	if _, err = store.GetEscalation(ctx, id); errors.Is(err, escalation.ErrNotFound) {
		e.mu.Lock()
		row, ok := e.pending[id]
		e.mu.Unlock()
		if !ok {
			return nil, escalation.ErrNotFound
		}
		if row.CreatedAt.IsZero() {
			row.CreatedAt = time.Unix(1, 0).UTC()
		}
		if _, err = store.InsertEscalation(ctx, &row); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if _, err = e.Source.ResolveEscalation(ctx, id, answer, actor); err != nil {
		return nil, err
	}
	return store.ResolveEscalationAndAcknowledge(ctx, id, answer, actor, ack)
}
