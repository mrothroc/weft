package entityservice

import (
	"context"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// decisionsAdapter wires KindDecision into Provider. Translates neutral
// entity ops to *service.DecisionService calls.
//
// Filter field translation:
//
//   - "project_id" (eq) -> storage.DecisionFilter.ProjectID
//   - "decision_type" (eq) -> storage.DecisionFilter.DecisionType
//   - "status" (eq) -> storage.DecisionFilter.Status
//
// Payload fields (Create only — DecisionService has no Update/Delete):
//
//   - "project_id"
//   - "title"
//   - "description"
//   - "decision_type"
//   - "rationale"
//   - "alternatives" ([]string)
//   - "decided_by"
//
// Authoring requirements and allowed values come from the generated recording policy.
//
// Capabilities.Update / Delete are false because DecisionService does
// not currently expose those operations (decisions are append-only at
// the service layer).
type decisionsAdapter struct {
	svc *service.DecisionService
}

func newDecisionsAdapter(svc *service.DecisionService) *kindAdapter {
	a := &decisionsAdapter{svc: svc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Create: true,
			Get:    true,
			List:   true,
		},
		create: a.create,
		get:    a.get,
		list:   a.list,
	}
}

func (a *decisionsAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	projectID, err := payloadString(op.Data, "project_id")
	if err != nil {
		return entity.Record{}, err
	}
	title, err := payloadString(op.Data, "title")
	if err != nil {
		return entity.Record{}, err
	}
	desc, err := payloadString(op.Data, "description")
	if err != nil {
		return entity.Record{}, err
	}
	decisionType, err := payloadString(op.Data, "decision_type")
	if err != nil {
		return entity.Record{}, err
	}
	rationale, err := payloadString(op.Data, "rationale")
	if err != nil {
		return entity.Record{}, err
	}
	alternatives, err := payloadStringSlice(op.Data, "alternatives")
	if err != nil {
		return entity.Record{}, err
	}
	decidedBy, err := payloadString(op.Data, "decided_by")
	if err != nil {
		return entity.Record{}, err
	}
	d, err := a.svc.Create(ctx, model.CreateDecision{
		ProjectID:    projectID,
		Title:        title,
		Description:  desc,
		DecisionType: decisionType,
		Rationale:    rationale,
		Alternatives: alternatives,
		DecidedBy:    decidedBy,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return decisionToRecord(d), nil
}

func (a *decisionsAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("decision Ref.ID is required")
	}
	d, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return decisionToRecord(d), nil
}

func (a *decisionsAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"project_id":    true,
		"decision_type": true,
		"status":        true,
	}); err != nil {
		return nil, err
	}
	projectID, err := filterEqString(op.Filter, "project_id")
	if err != nil {
		return nil, err
	}
	decisionType, err := filterEqString(op.Filter, "decision_type")
	if err != nil {
		return nil, err
	}
	status, err := filterEqString(op.Filter, "status")
	if err != nil {
		return nil, err
	}
	offset, err := pageOffset(op.Page.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := a.svc.List(ctx, storage.DecisionFilter{
		ProjectID:    projectID,
		DecisionType: decisionType,
		Status:       status,
		Limit:        op.Page.Limit,
		Offset:       offset,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, decisionToRecord(&rows[i]))
	}
	return out, nil
}

func decisionToRecord(d *model.Decision) entity.Record {
	if d == nil {
		return entity.Record{}
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindDecision, ID: d.ID},
		Lifecycle: entity.LifecycleStage(d.Status),
		Version:   occToken(d.UpdatedAt),
		CreatedAt: d.CreatedAt,
		UpdatedAt: d.UpdatedAt,
		Data: map[string]any{
			"id":            d.ID,
			"project_id":    d.ProjectID,
			"title":         d.Title,
			"description":   d.Description,
			"decision_type": d.DecisionType,
			"status":        d.Status,
			"rationale":     d.Rationale,
			"alternatives":  append([]string(nil), d.Alternatives...),
			"decided_by":    d.DecidedBy,
			"impact_level":  d.ImpactLevel,
			"confidence":    d.Confidence,
			"created_at":    timeToAny(d.CreatedAt),
			"updated_at":    timeToAny(d.UpdatedAt),
		},
	}
}
