package app

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/plugin"
)

// DispatchRefusalReader uses the same pinned component routes as submission.
func DispatchRefusalReader(root string, router *plugin.ComponentRouter) admissionstore.RefusalReader {
	return func(ctx context.Context, r admissionstore.Record, p daemonproto.DispatchRefusalReadParams) (json.RawMessage, func() error, error) {
		mode, err := ResolveDaemonOwner(router, root)
		if err != nil {
			return nil, nil, err
		}
		raw, validate, err := dispatch.ReadDispatchRefusal(plugin.WithPrivateDiagnostics(ctx), r, p, root, mode.Owner, newNamedPlacements(router, root), newDaemonInvoke(router), router.ValidateBindings)
		if err != nil && !plugin.IsDaemonRestartRequired(err) {
			return nil, nil, admissionstore.ErrRefusalUnproven
		}
		return raw, validate, err
	}
}
