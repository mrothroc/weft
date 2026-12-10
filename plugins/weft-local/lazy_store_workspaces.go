package weftlocal

import (
	"context"
	"fmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.WorkspaceStore = (*lazyStore)(nil)

func (l *lazyStore) workspaceStoreWrite(ctx context.Context) (storage.WorkspaceStore, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	w, ok := s.(storage.WorkspaceStore)
	if !ok {
		return nil, fmt.Errorf("workspace storage is unavailable")
	}
	return w, nil
}

func (l *lazyStore) CreateWorkspace(ctx context.Context, p model.CreateWorkspace) (*model.Workspace, error) {
	s, err := l.workspaceStoreWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateWorkspace(ctx, p)
}

func (l *lazyStore) GetWorkspaceByName(ctx context.Context, name string) (*model.Workspace, error) {
	s, err := l.workspaceStoreRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetWorkspaceByName(ctx, name)
}

func (l *lazyStore) ListWorkspaces(ctx context.Context) ([]model.Workspace, error) {
	s, err := l.workspaceStoreRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListWorkspaces(ctx)
}

func (l *lazyStore) AssignWorkspace(ctx context.Context, name, projectID string) (*model.WorkspaceAssignment, error) {
	s, err := l.workspaceStoreWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.AssignWorkspace(ctx, name, projectID)
}

func (l *lazyStore) UnassignWorkspace(ctx context.Context, name, projectID string) error {
	s, err := l.workspaceStoreWrite(ctx)
	if err != nil {
		return err
	}
	return s.UnassignWorkspace(ctx, name, projectID)
}

func (l *lazyStore) ListWorkspaceAssignments(ctx context.Context, name string) ([]model.WorkspaceAssignment, error) {
	s, err := l.workspaceStoreRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListWorkspaceAssignments(ctx, name)
}

func (l *lazyStore) workspaceStoreRead(ctx context.Context) (storage.WorkspaceStore, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	view, ok := s.(storage.WorkspaceStore)
	if !ok {
		return nil, fmt.Errorf("resolved store lacks WorkspaceStore")
	}
	return view, nil
}
