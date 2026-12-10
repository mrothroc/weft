package storage

import (
	"context"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// WorkspaceStore is an additive capability. Existing Store consumers need not
// implement workspace operations to retain their current query semantics.
type WorkspaceStore interface {
	CreateWorkspace(context.Context, model.CreateWorkspace) (*model.Workspace, error)
	GetWorkspaceByName(context.Context, string) (*model.Workspace, error)
	ListWorkspaces(context.Context) ([]model.Workspace, error)
	AssignWorkspace(context.Context, string, string) (*model.WorkspaceAssignment, error)
	UnassignWorkspace(context.Context, string, string) error
	ListWorkspaceAssignments(context.Context, string) ([]model.WorkspaceAssignment, error)
}
