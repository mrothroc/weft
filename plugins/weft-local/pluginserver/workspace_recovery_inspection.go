package pluginserver

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func registerWorkspaceRecoveryInspection(registry *Registry, source, storePath string) {
	registry.Register("daemon", daemonproto.MethodWorkspaceRecoveryHolds, func(ctx context.Context, raw json.RawMessage) (_ json.RawMessage, err error) {
		var params *struct{}
		if err := daemonproto.DecodeClosed(raw, &params); err != nil {
			return nil, err
		}
		if params == nil {
			return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "workspace recovery holds requires an empty object")
		}
		store, err := sqlite.NewInspection(storePath)
		if err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInternal, "could not open recovery inventory")
		}
		defer func() { err = errors.Join(err, store.Close()) }()
		rows, err := store.ListWorkspaceRecoveryHolds(ctx, source)
		if err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInternal, "could not read recovery inventory")
		}
		return json.Marshal(daemonproto.WorkspaceRecoveryHolds{Holds: rows})
	})
}
