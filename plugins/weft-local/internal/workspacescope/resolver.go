// Package workspacescope adapts an injected workspace name and local workspace
// storage to the shared rule. Public list/search handlers invoke it before querying rows.
package workspacescope

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	contract "wefthq.dev/weft/sdlc-contract/workspacescope"
)

// Resolve refreshes membership on each call. The host supplies the workspace
// name through WEFT_WORKSPACE; explicit selection bypasses membership lookup.
func Resolve(ctx context.Context, store storage.WorkspaceStore, workspaceName string, req contract.Request) contract.Result {
	return contract.Resolve(req, func() (contract.Workspace, error) {
		if workspaceName == "" {
			return contract.Workspace{}, nil
		}
		if store == nil {
			return contract.Workspace{}, fmt.Errorf("workspace storage is unavailable")
		}
		w, err := store.GetWorkspaceByName(ctx, workspaceName)
		if errors.Is(err, model.ErrNotFound) {
			return contract.Workspace{}, nil
		}
		if err != nil {
			return contract.Workspace{}, err
		}
		assignments, err := store.ListWorkspaceAssignments(ctx, workspaceName)
		if err != nil {
			return contract.Workspace{}, err
		}
		projects, ok := store.(storage.ProjectStore)
		if len(assignments) > 0 && !ok {
			return contract.Workspace{}, fmt.Errorf("workspace membership validation is unavailable")
		}
		ids := make([]string, 0, len(assignments))
		for _, a := range assignments {
			if _, err := projects.GetProject(ctx, a.ProjectID); err != nil {
				return contract.Workspace{}, fmt.Errorf("invalid workspace membership: %w", err)
			}
			ids = append(ids, a.ProjectID)
		}
		return contract.Workspace{ID: w.ID, Name: w.Name, ProjectIDs: ids}, nil
	})
}
