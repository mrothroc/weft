package pluginserver

import (
	"context"
	"encoding/json"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/gitland"
)

func registerGitLand(registry *Registry, plugin *weftlocal.Plugin) []string {
	provider := gitland.New(plugin.DaemonCapabilities().ProjectRoot(), plugin.RuntimeInputs())
	registerGitLandMethod(registry, wire.MethodGitLandReadTarget, wire.DecodeGitLandReadTargetRequest, provider.ReadTarget)
	registerGitLandMethod(registry, wire.MethodGitLandPrepare, wire.DecodeGitLandPrepareRequest, provider.Prepare)
	registerGitLandMethod(registry, wire.MethodGitLandApply, wire.DecodeGitLandApplyRequest, provider.Apply)
	registerGitLandMethod(registry, wire.MethodGitLandRelease, wire.DecodeGitLandReleaseRequest, provider.Release)
	return []string{wire.ComponentGitHost}
}

func registerGitLandMethod[Request, Response any](registry *Registry, method string,
	decode func(json.RawMessage) (Request, error), call func(context.Context, Request) (Response, error)) {
	registry.Register(wire.ComponentGitHost, method, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if _, authorized := localOperatorPrincipal(); !authorized {
			return nil, wire.Error(transport.ProtocolCodeUnauthorized, "landing requires the local operator")
		}
		request, err := decode(raw)
		if err != nil {
			return nil, err
		}
		response, err := call(ctx, request)
		if err != nil {
			return nil, err
		}
		return json.Marshal(response)
	})
}
