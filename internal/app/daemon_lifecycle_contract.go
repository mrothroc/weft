package app

import (
	"context"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func (e *guardedDaemonEnqueuer) ProviderName() string {
	if p, ok := e.enqueuer.(interface{ ProviderName() string }); ok {
		return p.ProviderName()
	}
	return "selected daemon provider"
}
func (e *guardedDaemonEnqueuer) ValidateLifecycleContract(ctx context.Context) error {
	if err := e.check("enqueue lifecycle contract"); err != nil {
		return err
	}
	p, ok := e.enqueuer.(dispatch.LifecycleContractProvider)
	if !ok {
		return dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "lifecycle contract", nil)
	}
	return p.ValidateLifecycleContract(ctx)
}
