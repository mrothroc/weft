package weftlocal

import (
	"context"
	"time"

	guide "wefthq.dev/weft/plugins/weft-local/guidance"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// --- Journey handlers ---

func (p *Plugin) registerJourneyHandlers() {
	type journeyParams struct {
		Action      string     `json:"action"`
		ID          string     `json:"id,omitempty"`
		JourneyID   string     `json:"journey_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
		EpicID      string     `json:"epic_id,omitempty"`
		Name        string     `json:"name,omitempty"`
		Description string     `json:"description,omitempty"`
		Status      string     `json:"status,omitempty"`
		Priority    int        `json:"priority,omitempty"`
		DueDate     *time.Time `json:"due_date,omitempty"`
		Limit       int        `json:"limit,omitempty"`
		Offset      int        `json:"offset,omitempty"`
	}

	type updateJourneyParams struct {
		ClearFields []string   `json:"clear_fields,omitempty"`
		Action      string     `json:"action"`
		ID          string     `json:"id"`
		JourneyID   string     `json:"journey_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
		EpicID      *string    `json:"epic_id,omitempty"`
		Name        *string    `json:"name,omitempty"`
		Description *string    `json:"description,omitempty"`
		Status      *string    `json:"status,omitempty"`
		Priority    *int       `json:"priority,omitempty"`
		DueDate     *time.Time `json:"due_date,omitempty"`
	}

	registerHandler(p, "journeys", "list", "journey", func(ctx context.Context, req scopedReadParams) (HandlerResult, error) {
		resolved, scopeErr := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		pg := parsePagination(req.Limit, req.Offset)
		journeys, err := p.services.entity.Journeys.List(ctx, storage.JourneyFilter{
			ProjectIDs: resolvedProjects(resolved),
			EpicID:     req.EpicID,
			Status:     req.Status,
			Limit:      pg.Limit + 1, // fetch one extra to detect has_more
			Offset:     pg.Offset,
		})
		return scopedPage(p, journeys, err, pg, resolved, map[string]any{"epic_id": req.EpicID, "status": req.Status})
	})

	registerHandler(p, "journeys", "get", "journey", func(ctx context.Context, req journeyParams) (HandlerResult, error) {
		journey, err := p.services.entity.Journeys.Get(ctx, coalesceID(req.JourneyID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		return result(journey), nil
	}, func(req journeyParams) error {
		return requireFields(field("journey_id", coalesceID(req.JourneyID, req.ID)))
	})

	registerHandler(p, "journeys", "create", "journey", func(ctx context.Context, req journeyParams) (HandlerResult, error) {
		journey, err := p.services.entity.Journeys.Create(ctx, model.CreateJourney{
			EpicID:      req.EpicID,
			Name:        req.Name,
			Description: req.Description,
			Priority:    req.Priority,
			DueDate:     req.DueDate,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return guidedResult(journey, guide.JourneyCreateGuidance(journey.ID, journey.Name)), nil
	})

	registerHandler(p, "journeys", "update", "journey", func(ctx context.Context, req updateJourneyParams) (HandlerResult, error) {
		if err := service.ApplyTextUpdate(req.ClearFields,
			service.UpdateTextField{Name: "name", Value: &req.Name},
			service.UpdateTextField{Name: "description", Value: &req.Description, Clearable: true},
		); err != nil {
			return HandlerResult{}, err
		}

		upd := model.UpdateJourney{
			EpicID:      req.EpicID,
			Name:        req.Name,
			Description: req.Description,
			Status:      req.Status,
			Priority:    req.Priority,
		}
		if req.DueDate != nil {
			upd.DueDate = &req.DueDate
		}
		journey, err := p.services.entity.Journeys.Update(ctx, coalesceID(req.JourneyID, req.ID), upd)
		if err != nil {
			return HandlerResult{}, err
		}
		service.LogTextClear(ctx, "journey", journey.ID, req.ClearFields)
		return result(journey), nil
	}, func(req updateJourneyParams) error {
		return requireFields(field("journey_id", coalesceID(req.JourneyID, req.ID)))
	})

	registerHandler(p, "journeys", "delete", "journey", func(ctx context.Context, req journeyParams) (HandlerResult, error) {
		if err := p.services.entity.Journeys.Delete(ctx, coalesceID(req.JourneyID, req.ID)); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	}, func(req journeyParams) error {
		return requireFields(field("journey_id", coalesceID(req.JourneyID, req.ID)))
	})
}
