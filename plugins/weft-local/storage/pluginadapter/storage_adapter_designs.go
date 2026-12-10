package pluginadapter

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// --- DesignStore ---

func (s *StorageAdapter) ListDesigns(ctx context.Context, f storage.DesignFilter) ([]model.Design, error) {
	project, empty, err := wireProject(f.ProjectID, f.ProjectIDs)
	if err != nil {
		return nil, err
	}
	if empty {
		return []model.Design{}, nil
	}
	f.ProjectID = project
	var result []model.Design
	err = s.sendListAndDecode(ctx, "list", entityRequest{Entity: "designs", Filter: struct {
		storage.DesignFilter
		AllProjects bool `json:"all_projects,omitempty"`
	}{f, f.ProjectID == ""}}, &result)
	return result, err
}

func (s *StorageAdapter) GetDesign(ctx context.Context, id string) (*model.Design, error) {
	var result model.Design
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "designs", ID: id}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error) {
	var result model.Design
	err := s.sendAndDecode(ctx, "get", entityRequest{Entity: "designs", Filter: map[string]string{"task_id": taskID}}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	var result model.Design
	err := s.sendAndDecode(ctx, "create", entityRequest{Entity: "designs", Body: p}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) UpdateDesign(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error) {
	body, err := marshalBodyWithExpectedUpdatedAt(p, p.ExpectedUpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("marshaling update design body: %w", err)
	}
	var result model.Design
	err = s.sendAndDecode(ctx, "update", entityRequest{Entity: "designs", ID: id, Body: body}, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *StorageAdapter) DeleteDesign(ctx context.Context, id string) error {
	_, err := s.send(ctx, "delete", entityRequest{Entity: "designs", ID: id})
	return err
}
