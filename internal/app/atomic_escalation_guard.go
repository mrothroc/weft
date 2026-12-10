package app

import (
	"context"
	"database/sql"

	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/daemon/escalation"
)

func (p *guardedEscalations) DatabasePath(ctx context.Context) (string, error) {
	if err := p.check("atomic escalation database"); err != nil {
		return "", err
	}
	provider, ok := p.provider.(escalation.AtomicResolver)
	if !ok {
		return "", dispatcherrors.ErrAtomicResolutionUnavailable
	}
	return provider.DatabasePath(ctx)
}
func (p *guardedEscalations) ResolveEscalationAndAcknowledge(ctx context.Context, id, answer, actor string, ack func(context.Context, *sql.Tx) error) (*escalation.Escalation, error) {
	if err := p.check("atomic escalation settlement"); err != nil {
		return nil, err
	}
	provider, ok := p.provider.(escalation.AtomicResolver)
	if !ok {
		return nil, dispatcherrors.ErrAtomicResolutionUnavailable
	}
	return provider.ResolveEscalationAndAcknowledge(ctx, id, answer, actor, ack)
}

var _ escalation.AtomicResolver = (*guardedEscalations)(nil)
