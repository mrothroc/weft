package mcp

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func (e *ProtocolEnqueuer) TransferSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchTransferParams) (out daemonproto.SchedulerDispatchTransferResult, err error) {
	if e == nil || e.invoke == nil {
		return out, dispatch.NewProviderLifecycleUnavailable("selected daemon provider", "scheduler transfer", nil)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeSchedulerDispatchTransferParams(raw); err != nil {
		return out, err
	}
	raw, err = e.invoke(ctx, daemonproto.MethodSchedulerDispatchTransfer, raw)
	if err != nil {
		return out, dispatch.SafeLifecycleDiagnostic(err)
	}
	result, err := daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerDispatchTransfer, p, raw)
	if err != nil {
		return out, err
	}
	return result.(daemonproto.SchedulerDispatchTransferResult), nil
}
