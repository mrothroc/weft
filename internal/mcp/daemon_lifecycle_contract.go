package mcp

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

func (e *ProtocolEnqueuer) WithProviderName(name func() string) *ProtocolEnqueuer {
	e.providerName = name
	return e
}
func (e *ProtocolEnqueuer) ProviderName() string {
	if e != nil && e.providerName != nil {
		if name := e.providerName(); name != "" {
			return name
		}
	}
	return "daemon provider"
}
func (e *ProtocolEnqueuer) ValidateLifecycleContract(ctx context.Context) error {
	unavailable := func(cause error) error {
		return dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), daemonproto.MethodDispatchLifecycleContract, cause)
	}
	if e == nil || e.invoke == nil {
		return unavailable(nil)
	}
	ctx = plugin.WithPrivateDiagnostics(ctx)
	// Re-read through the pinned owner; no namespace cache survives replacement.
	raw, err := e.invoke(ctx, hostproto.MethodRunContract, nil)
	if err != nil {
		return unavailable(err)
	}
	run, err := hostproto.DecodeRunContractResult(raw)
	if err != nil || run.PoolAdmissionDedup != hostproto.PoolAdmissionDedupContract || run.DedupNamespaceID == "" {
		return unavailable(err)
	}
	params, _ := json.Marshal(daemonproto.DispatchLifecycleContractParams{Version: daemonproto.DispatchLifecycleVersion})
	raw, err = e.invoke(ctx, daemonproto.MethodDispatchLifecycleContract, params)
	if err != nil {
		return unavailable(err)
	}
	contract, err := daemonproto.DecodeDispatchLifecycleContractResult(raw)
	if err != nil || contract.ProviderNamespace != run.DedupNamespaceID {
		return unavailable(err)
	}
	return nil
}
