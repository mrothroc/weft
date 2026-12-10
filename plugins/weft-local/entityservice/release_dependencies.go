package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// releaseDependenciesAdapter wires KindReleaseDependency into Provider.
// Translates neutral entity ops to *service.ReleaseDependencyService
// calls. Same immutable-edge semantics as taskDependenciesAdapter.
//
// Filter field translation:
//
//   - "release_id" (eq) -> storage.ReleaseDependencyFilter.ReleaseID
//   - "depends_on_release_id" (eq) -> storage.ReleaseDependencyFilter.DependsOnReleaseID
//
// Payload fields (Create only):
//
//   - "release_id"
//   - "depends_on_release_id"
type releaseDependenciesAdapter struct {
	svc *service.ReleaseDependencyService
}

func newReleaseDependenciesAdapter(svc *service.ReleaseDependencyService) *kindAdapter {
	a := &releaseDependenciesAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Create: true,
			List:   true,
			Delete: true,
		},
		create: a.create,
		list:   a.list,
		delete: a.delete,
	}
}

func (a *releaseDependenciesAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	releaseID, err := payloadString(op.Data, "release_id")
	if err != nil {
		return entity.Record{}, err
	}
	dependsOn, err := payloadString(op.Data, "depends_on_release_id")
	if err != nil {
		return entity.Record{}, err
	}
	dep, err := a.svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          releaseID,
		DependsOnReleaseID: dependsOn,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return releaseDependencyToRecord(dep), nil
}

func (a *releaseDependenciesAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"release_id":            true,
		"depends_on_release_id": true,
	}); err != nil {
		return nil, err
	}
	releaseID, err := filterEqString(op.Filter, "release_id")
	if err != nil {
		return nil, err
	}
	dependsOn, err := filterEqString(op.Filter, "depends_on_release_id")
	if err != nil {
		return nil, err
	}
	// Pagination is unsupported (storage.ReleaseDependencyFilter has no
	// Limit/Offset fields); match the task_dependency adapter's
	// fail-loud behavior.
	if op.Page.Cursor != "" {
		return nil, errInvalidf("release_dependency: pagination cursor unsupported")
	}
	rows, err := a.svc.ListDependencies(ctx, storage.ReleaseDependencyFilter{
		ReleaseID:          releaseID,
		DependsOnReleaseID: dependsOn,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, releaseDependencyToRecord(&rows[i]))
	}
	return out, nil
}

func (a *releaseDependenciesAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("release_dependency Ref.ID is required")
	}
	return translateError(a.svc.RemoveDependency(ctx, op.Ref.ID))
}

func releaseDependencyToRecord(d *model.ReleaseDependency) entity.Record {
	if d == nil {
		return entity.Record{}
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindReleaseDependency, ID: d.ID},
		Version:   occToken(d.CreatedAt),
		CreatedAt: d.CreatedAt,
		UpdatedAt: d.CreatedAt,
		Data: map[string]any{
			"id":                    d.ID,
			"release_id":            d.ReleaseID,
			"depends_on_release_id": d.DependsOnReleaseID,
			"created_at":            timeToAny(d.CreatedAt),
		},
	}
}
