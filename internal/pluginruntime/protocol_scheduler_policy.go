package pluginruntime

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func routeSchedulerPolicy(ctx context.Context, router *plugin.ComponentRouter, selection *daemonproto.SchedulerDispatchSelection, kind string, params, out any) error {
	if selection == nil {
		return routeDaemon(ctx, router, kind, params, out)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	request := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selection.Origin.ProviderNamespace, RepoRoot: selection.Origin.RepoRoot, Limit: 1, Policy: &daemonproto.SchedulerDispatchPolicyRequest{Selection: *selection, Kind: kind, Parameters: raw}}
	encoded, err := json.Marshal(request)
	if err != nil {
		return err
	}
	request, err = daemonproto.DecodeSchedulerDispatchReconcileParams(encoded)
	if err != nil {
		return err
	}
	var result json.RawMessage
	if err = routeDaemon(ctx, router, daemonproto.MethodSchedulerDispatchReconcile, request, &result); err != nil {
		return err
	}
	value, err := daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerDispatchReconcile, request, result)
	if err != nil {
		return err
	}
	response := value.(daemonproto.SchedulerDispatchReconcileResult)
	return daemonproto.DecodeParams(response.Policy.Result, out, "scheduler policy result")
}
