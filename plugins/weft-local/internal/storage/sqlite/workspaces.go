package sqlite

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.WorkspaceStore = (*SQLiteStore)(nil)
var _ storage.WorkspaceStore = (*txStore)(nil)

func scanWorkspace(s scanner) (model.Workspace, error) {
	var w model.Workspace
	var created, updated string
	if err := s.Scan(&w.ID, &w.Name, &w.Description, &created, &updated); err != nil {
		return w, err
	}
	var err error
	w.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return w, err
	}
	w.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	return w, err
}
func getWorkspaceByName(ctx context.Context, q querier, name string) (*model.Workspace, error) {
	return getByID(ctx, q, "SELECT id,name,description,created_at,updated_at FROM workspaces WHERE name = ?", name, "workspace", scanWorkspace)
}
func createWorkspace(ctx context.Context, q querier, p model.CreateWorkspace) (*model.Workspace, error) {
	if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Name) != p.Name {
		return nil, fmt.Errorf("workspace name must be non-empty without surrounding whitespace: %w", model.ErrInvalid)
	}
	id, err := model.GenerateID()
	if err != nil {
		return nil, err
	}
	now := formatTime(time.Now())
	_, err = q.ExecContext(ctx, "INSERT INTO workspaces (id,name,description,created_at,updated_at) VALUES (?,?,?,?,?)", id, p.Name, p.Description, now, now)
	if isUniqueConstraintError(err) {
		return nil, fmt.Errorf("workspace already exists: %w", model.ErrConflict)
	}
	if err != nil {
		return nil, fmt.Errorf("creating workspace: %w", err)
	}
	return getWorkspaceByName(ctx, q, p.Name)
}
func listWorkspaces(ctx context.Context, q querier) ([]model.Workspace, error) {
	return finishList(ctx, q, "SELECT id,name,description,created_at,updated_at FROM workspaces", nil, nil, 0, 0, "workspace", scanWorkspace)
}
func scanWorkspaceAssignment(s scanner) (model.WorkspaceAssignment, error) {
	var a model.WorkspaceAssignment
	var created, updated string
	if err := s.Scan(&a.ID, &a.WorkspaceID, &a.WorkspaceName, &a.ProjectID, &created, &updated); err != nil {
		return a, err
	}
	var err error
	a.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return a, err
	}
	a.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	return a, err
}

const assignmentSelect = "SELECT a.id,a.workspace_id,w.name,a.project_id,a.created_at,a.updated_at FROM workspace_assignments a JOIN workspaces w ON w.id=a.workspace_id"

func listWorkspaceAssignments(ctx context.Context, q querier, name string) ([]model.WorkspaceAssignment, error) {
	rows, err := q.QueryContext(ctx, assignmentSelect+" WHERE w.name = ? ORDER BY a.project_id, a.id", name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []model.WorkspaceAssignment{}
	for rows.Next() {
		a, err := scanWorkspaceAssignment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func assignWorkspace(ctx context.Context, q querier, name, projectID string) (*model.WorkspaceAssignment, error) {
	if name == "" || projectID == "" {
		return nil, fmt.Errorf("workspace_name and project_id are required: %w", model.ErrInvalid)
	}
	w, err := getWorkspaceByName(ctx, q, name)
	if err != nil {
		return nil, err
	}
	if _, err = getProject(ctx, q, projectID); err != nil {
		return nil, err
	}
	id, err := model.GenerateID()
	if err != nil {
		return nil, err
	}
	now := formatTime(time.Now())
	_, err = q.ExecContext(ctx, "INSERT INTO workspace_assignments (id,workspace_id,project_id,created_at,updated_at) VALUES (?,?,?,?,?) ON CONFLICT(workspace_id,project_id) DO NOTHING", id, w.ID, projectID, now, now)
	if err != nil {
		return nil, fmt.Errorf("assigning workspace: %w", err)
	}
	a, err := scanWorkspaceAssignment(q.QueryRowContext(ctx, assignmentSelect+" WHERE w.name = ? AND a.project_id = ?", name, projectID))
	if err != nil {
		return nil, err
	}
	return &a, nil
}
func unassignWorkspace(ctx context.Context, q querier, name, projectID string) error {
	if name == "" || projectID == "" {
		return fmt.Errorf("workspace_name and project_id are required: %w", model.ErrInvalid)
	}
	_, err := q.ExecContext(ctx, "DELETE FROM workspace_assignments WHERE workspace_id IN (SELECT id FROM workspaces WHERE name = ?) AND project_id = ?", name, projectID)
	return err
}

func (s *SQLiteStore) CreateWorkspace(ctx context.Context, p model.CreateWorkspace) (*model.Workspace, error) {
	return createWorkspace(ctx, s.db, p)
}

func (s *SQLiteStore) GetWorkspaceByName(ctx context.Context, name string) (*model.Workspace, error) {
	return getWorkspaceByName(ctx, s.db, name)
}

func (s *SQLiteStore) ListWorkspaces(ctx context.Context) ([]model.Workspace, error) {
	return listWorkspaces(ctx, s.db)
}

func (s *SQLiteStore) AssignWorkspace(ctx context.Context, name, projectID string) (*model.WorkspaceAssignment, error) {
	return assignWorkspace(ctx, s.db, name, projectID)
}

func (s *SQLiteStore) UnassignWorkspace(ctx context.Context, name, projectID string) error {
	return unassignWorkspace(ctx, s.db, name, projectID)
}

func (s *SQLiteStore) ListWorkspaceAssignments(ctx context.Context, name string) ([]model.WorkspaceAssignment, error) {
	return listWorkspaceAssignments(ctx, s.db, name)
}

func (t *txStore) CreateWorkspace(ctx context.Context, p model.CreateWorkspace) (*model.Workspace, error) {
	return createWorkspace(ctx, t.tx, p)
}

func (t *txStore) GetWorkspaceByName(ctx context.Context, name string) (*model.Workspace, error) {
	return getWorkspaceByName(ctx, t.tx, name)
}

func (t *txStore) ListWorkspaces(ctx context.Context) ([]model.Workspace, error) {
	return listWorkspaces(ctx, t.tx)
}

func (t *txStore) AssignWorkspace(ctx context.Context, name, projectID string) (*model.WorkspaceAssignment, error) {
	return assignWorkspace(ctx, t.tx, name, projectID)
}

func (t *txStore) UnassignWorkspace(ctx context.Context, name, projectID string) error {
	return unassignWorkspace(ctx, t.tx, name, projectID)
}

func (t *txStore) ListWorkspaceAssignments(ctx context.Context, name string) ([]model.WorkspaceAssignment, error) {
	return listWorkspaceAssignments(ctx, t.tx, name)
}
