package app

import (
	"context"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type guardedRemoteEscalations struct {
	*guardedEscalations
	remote dispatch.RemoteSettlementProvider
}

func (p *guardedRemoteEscalations) Backend(ctx context.Context) (daemonproto.DispatchSettlementBackend, error) {
	if err := p.check("remote escalation settlement"); err != nil {
		return nil, err
	}
	b, err := p.remote.Backend(ctx)
	if err != nil {
		return nil, err
	}
	return dispatch.NewBoundSettlementBackend(b, p.check), nil
}
func (p *guardedRemoteEscalations) PendingForTask(ctx context.Context, task string) ([]dispatch.RemoteEscalationContext, error) {
	if err := p.check("remote escalation context"); err != nil {
		return nil, err
	}
	return p.remote.PendingForTask(ctx, task)
}
