package pluginserver

import (
	"context"
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// The harness owns the launch signer; the provider receives only public trust.
func registerTaskAdhocHandlers(t *testing.T, r *Registry, p *weftlocal.Plugin, issuer daemonproto.AdhocIssuerBootstrap, issuerErr error) []string {
	t.Helper()
	launcher := conformancetest.NewAdhocLauncher(t, issuer.Audience)
	methods := registerTaskAdhocLaunchHandlers(r, p, launcher.Bootstrap, issuerErr)
	if issuerErr == nil {
		launcher.Attach(t, func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			return r.HandleRequest(ctx, "fixture", hostproto.ComponentDaemon, method, raw)
		}, issuer)
	}
	return methods
}
