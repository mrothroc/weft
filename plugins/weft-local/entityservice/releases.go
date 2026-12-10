package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// releasesAdapter wires KindRelease into Provider. Translates neutral
// entity ops to *service.ReleaseService calls.
//
// Filter field translation:
//
//   - "project_id" (eq) -> storage.ReleaseFilter.ProjectID
//   - "status" (eq) -> storage.ReleaseFilter.Status
//   - "label" (eq) -> storage.ReleaseFilter.Label
//   - "include_archived" (eq, bool) -> storage.ReleaseFilter.IncludeArchived
//
// Payload fields:
//
//   - "project_id" (Create + Update)
//   - "name"
//   - "description"
//   - "status"
//   - "labels" ([]string)
//   - "reviewed_at" (Update only)
type releasesAdapter struct {
	svc *service.ReleaseService
}

func newReleasesAdapter(svc *service.ReleaseService) *kindAdapter {
	a := &releasesAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Create: true,
			Get:    true,
			List:   true,
			Update: true,
			Delete: true,
		},
		create: a.create,
		get:    a.get,
		list:   a.list,
		update: a.update,
		delete: a.delete,
	}
}

func (a *releasesAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	projectID, err := payloadString(op.Data, "project_id")
	if err != nil {
		return entity.Record{}, err
	}
	name, err := payloadString(op.Data, "name")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadString(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	status, err := payloadString(op.Data, "status")
	if err != nil {
		return entity.Record{}, err
	}
	labels, err := payloadStringSlice(op.Data, "labels")
	if err != nil {
		return entity.Record{}, err
	}
	r, err := a.svc.Create(ctx, model.CreateRelease{
		ProjectID:   projectID,
		Name:        name,
		Description: desc,
		Status:      status,
		Labels:      labels,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return releaseToRecord(r), nil
}

func (a *releasesAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("release Ref.ID is required")
	}
	r, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return releaseToRecord(r), nil
}

func (a *releasesAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"project_id":       true,
		"status":           true,
		"label":            true,
		"include_archived": true,
	}); err != nil {
		return nil, err
	}
	projectID, err := filterEqString(op.Filter, "project_id")
	if err != nil {
		return nil, err
	}
	status, err := filterEqString(op.Filter, "status")
	if err != nil {
		return nil, err
	}
	label, err := filterEqString(op.Filter, "label")
	if err != nil {
		return nil, err
	}
	includeArchived, err := filterEqBool(op.Filter, "include_archived")
	if err != nil {
		return nil, err
	}
	offset, err := pageOffset(op.Page.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := a.svc.List(ctx, storage.ReleaseFilter{
		ProjectID:       projectID,
		Status:          status,
		Label:           label,
		IncludeArchived: includeArchived,
		Limit:           op.Page.Limit,
		Offset:          offset,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, releaseToRecord(&rows[i]))
	}
	return out, nil
}

func (a *releasesAdapter) update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("release Ref.ID is required")
	}
	name, err := payloadStringPtr(op.Data, "name")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadStringPtr(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	status, err := payloadStringPtr(op.Data, "status")
	if err != nil {
		return entity.Record{}, err
	}
	projectID, err := payloadStringPtr(op.Data, "project_id")
	if err != nil {
		return entity.Record{}, err
	}
	labels, err := payloadStringSlicePtr(op.Data, "labels")
	if err != nil {
		return entity.Record{}, err
	}
	reviewedAt, err := payloadTimePtr(op.Data, "reviewed_at")
	if err != nil {
		return entity.Record{}, err
	}
	expected, err := parseOCCToken(op.IfMatchVersion)
	if err != nil {
		return entity.Record{}, err
	}
	r, err := a.svc.Update(ctx, op.Ref.ID, model.UpdateRelease{
		Name:              name,
		Description:       desc,
		Status:            status,
		ProjectID:         projectID,
		Labels:            labels,
		ReviewedAt:        reviewedAt,
		ExpectedUpdatedAt: expected,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return releaseToRecord(r), nil
}

func (a *releasesAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("release Ref.ID is required")
	}
	return translateError(a.svc.Delete(ctx, op.Ref.ID))
}

func releaseToRecord(r *model.Release) entity.Record {
	if r == nil {
		return entity.Record{}
	}
	data := map[string]any{
		"id":          r.ID,
		"project_id":  r.ProjectID,
		"name":        r.Name,
		"description": r.Description,
		"status":      r.Status,
		"labels":      append([]string(nil), r.Labels...),
		"created_at":  timeToAny(r.CreatedAt),
		"updated_at":  timeToAny(r.UpdatedAt),
	}
	if r.ReviewedAt != nil {
		data["reviewed_at"] = timePtrToAny(r.ReviewedAt)
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindRelease, ID: r.ID},
		Lifecycle: entity.LifecycleStage(r.Status),
		Version:   occToken(r.UpdatedAt),
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
		Data:      data,
	}
}
