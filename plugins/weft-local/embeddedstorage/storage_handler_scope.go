package embeddedstorage

import (
	"context"
	"encoding/json"
	"os"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	local "wefthq.dev/weft/plugins/weft-local/internal/workspacescope"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

// resolveStorageScope reads scope from the storage protocol's filter envelope.
// Body is reserved for mutations and cannot supply a list scope.
func resolveStorageScope(ctx context.Context, store storage.Store, params json.RawMessage) (scope.Result, []string, error) {
	var req struct {
		Filter struct {
			ProjectID   *string `json:"project_id"`
			AllProjects bool    `json:"all_projects"`
		} `json:"filter"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		return scope.Result{}, nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	}
	ws, _ := store.(storage.WorkspaceStore)
	resolved := local.Resolve(ctx, ws, os.Getenv("WEFT_WORKSPACE"), scope.Request{ProjectID: req.Filter.ProjectID, AllProjects: req.Filter.AllProjects})
	if resolved.Code != "" {
		return resolved, nil, &ProtocolError{Code: resolved.Code, Message: resolved.Message}
	}
	if resolved.AllProjects {
		return resolved, nil, nil
	}
	return resolved, resolved.ProjectIDs, nil
}

func scopedListEnvelope(v any, resolved scope.Result, filter any) (json.RawMessage, error) {
	raw, err := listEnvelope(v)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(filter)
	if err != nil {
		return nil, err
	}
	var applied map[string]any
	if err := json.Unmarshal(encoded, &applied); err != nil {
		return nil, err
	}
	delete(applied, "project_id")
	return local.Echo(raw, resolved, applied)
}

func decodeListFilter(params json.RawMessage, filter any) error {
	var req projectRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	}
	if len(req.Filter) > 0 {
		if err := json.Unmarshal(req.Filter, filter); err != nil {
			return &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
		}
	}
	return nil
}
