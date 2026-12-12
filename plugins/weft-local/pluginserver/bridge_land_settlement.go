package pluginserver

import (
	"context"
	"encoding/json"
	"path/filepath"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// landSettlement serves the post-landing settlement method. It resolves the
// named task through the plugin's ordinary completion path and reports the
// provider's status decision.
type landSettlement struct{ plugin *weftlocal.Plugin }

func (l landSettlement) register(r *Registry) {
	r.Register("storage", wire.MethodLandSettle, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		req, err := wire.DecodeLandSettlementRequest(raw)
		if err != nil {
			return nil, err
		}
		actor, authorized := localOperatorPrincipal()
		root, rootErr := filepath.EvalSymlinks(l.plugin.DaemonCapabilities().ProjectRoot())
		if !authorized || rootErr != nil || root != req.Scope.Project {
			return nil, wire.Error(transport.ProtocolCodeUnauthorized, "landing settlement requires the project operator")
		}
		response, err := l.plugin.SettleLanding(ctx, req, actor)
		if err != nil {
			return nil, err
		}
		return json.Marshal(response)
	}))
}
