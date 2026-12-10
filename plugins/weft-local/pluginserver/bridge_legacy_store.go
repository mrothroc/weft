package pluginserver

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/quest/migrate"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func registerLegacyStoreMigration(r *Registry, p *weftlocal.Plugin) {
	r.Register("storage", migrate.ProjectStoreMethod, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var req migrate.ProjectStoreRequest
		if err := jsonstrict.Decode(raw, &req); err != nil {
			return nil, &transport.ProtocolError{Code: transport.ProtocolCodeInvalid, Message: err.Error()}
		}
		result, err := p.LegacyStoreMigration(ctx, req)
		if err != nil {
			if result.Status == "" {
				return nil, err
			}
			// The transport's error response has no Result. Keep the migration
			// outcome and recovery artifacts in its structured details.
			return nil, &transport.ProtocolError{
				Code:    transport.ProtocolCodeInternal,
				Message: err.Error(),
				Details: map[string]any{
					"error_kind":                     migrate.ProjectStoreFinishErrorKind,
					migrate.ProjectStoreResultDetail: result,
				},
			}
		}
		return json.Marshal(result)
	}))
}
