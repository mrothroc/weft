package embeddedstorage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func registerWorkspaceHandlers(d *storageDispatcher, store storage.Store) {
	// Resolve the optional capability only on invocation, preserving lazy startup
	// and the nil-store method-catalog enumeration contract.
	handler := func(method, entity string) HandlerFunc {
		return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			ws, ok := store.(storage.WorkspaceStore)
			if !ok {
				return nil, &ProtocolError{Code: ProtocolCodeInternal, Message: "workspace storage is unavailable"}
			}
			var req projectRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("parse workspace request: %v", err)}
			}
			var value any
			var err error
			switch {
			case entity == "workspaces" && method == "create":
				var body model.CreateWorkspace
				if err = json.Unmarshal(req.Body, &body); err == nil {
					value, err = ws.CreateWorkspace(ctx, body)
				} else {
					return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
				}
			case entity == "workspaces" && method == "list":
				var rows []model.Workspace
				rows, err = ws.ListWorkspaces(ctx)
				value = map[string]any{"items": rows, "pagination": map[string]int{"total": len(rows)}}
			case entity == "workspaces" && method == "get":
				var filter struct {
					Name string `json:"name"`
				}
				if len(req.Filter) > 0 {
					if err = json.Unmarshal(req.Filter, &filter); err != nil {
						return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
					}
				}
				if filter.Name == "" {
					filter.Name = req.ID
				}
				if filter.Name == "" {
					return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: filter.name or id"}
				}
				value, err = ws.GetWorkspaceByName(ctx, filter.Name)
			default:
				var body struct {
					WorkspaceName string `json:"workspace_name"`
					ProjectID     string `json:"project_id"`
				}
				input := req.Body
				if method == "list" {
					input = req.Filter
				}
				if len(input) > 0 {
					if err = json.Unmarshal(input, &body); err != nil {
						return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
					}
				}
				if (method == "create" || method == "delete") && (strings.TrimSpace(body.WorkspaceName) == "" || strings.TrimSpace(body.ProjectID) == "") {
					return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required fields: workspace_name and project_id"}
				}
				switch method {
				case "create":
					value, err = ws.AssignWorkspace(ctx, body.WorkspaceName, body.ProjectID)
				case "delete":
					err = ws.UnassignWorkspace(ctx, body.WorkspaceName, body.ProjectID)
					value = map[string]bool{"deleted": true}
				case "list":
					var rows []model.WorkspaceAssignment
					rows, err = ws.ListWorkspaceAssignments(ctx, body.WorkspaceName)
					value = map[string]any{"items": rows, "pagination": map[string]int{"total": len(rows)}}
				}
			}
			if err != nil {
				return nil, mapStoreError(err, entity)
			}
			return marshalEntity(value)
		}
	}
	for _, method := range []string{"create", "list", "get"} {
		d.register(method, "workspaces", handler(method, "workspaces"))
	}
	for _, method := range []string{"create", "delete", "list"} {
		d.register(method, "workspace_assignments", handler(method, "workspace_assignments"))
	}
}
