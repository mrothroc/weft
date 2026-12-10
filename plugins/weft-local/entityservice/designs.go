package entityservice

import (
	"context"
	"strings"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// designsAdapter wires KindDesign into Provider. Translates neutral
// entity ops to *service.DesignService calls.
//
// Filter field translation:
//
//   - "task_id" (eq) -> storage.DesignFilter.TaskID
//   - "status" (eq) -> storage.DesignFilter.Status
//
// Payload fields (Create / Update):
//
//   - "task_id" (Create only)
//   - "content"
//   - "agent_id" (Create only; optional, falls back to current task claimant)
//   - "status" (Update only)
//   - "approver" (Update only)
//   - "reviewed_at" (Update only)
//
// Lifecycle: persisted design status changes flow through the Update path
// (via the "status" key); the service layer's runTransition handles
// process-gate validation. Capabilities.Lifecycle stays false because
// callers use Update for mutation, but Capabilities.Validate is true so
// callers can validate design transition intents before committing them.
type designsAdapter struct {
	svc     *service.DesignService
	taskSvc *service.TaskService
}

func newDesignsAdapter(svc *service.DesignService, taskSvc *service.TaskService) *kindAdapter {
	a := &designsAdapter{svc: svc, taskSvc: taskSvc}
	return &kindAdapter{
		capabilities: entity.Capabilities{
			Create:   true,
			Get:      true,
			List:     true,
			Update:   true,
			Delete:   true,
			Validate: true,
		},
		create:   a.create,
		get:      a.get,
		list:     a.list,
		update:   a.update,
		delete:   a.delete,
		validate: a.validate,
	}
}

func (a *designsAdapter) create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	taskID, err := payloadString(op.Data, "task_id")
	if err != nil {
		return entity.Record{}, err
	}
	content, err := payloadString(op.Data, "content")
	if err != nil {
		return entity.Record{}, err
	}
	author, err := payloadString(op.Data, "agent_id")
	if err != nil {
		return entity.Record{}, err
	}
	author = strings.TrimSpace(author)
	// Resolve the claimant before Create: DesignService may transition the task
	// and clear its claim after persistence. Lower-level entity callers may omit
	// identity, so an unavailable task reader or lookup leaves Author empty.
	if author == "" && a.taskSvc != nil {
		if task, taskErr := a.taskSvc.GetTask(ctx, taskID); taskErr == nil {
			author = strings.TrimSpace(task.ClaimedBy)
		}
	}
	d, err := a.svc.Create(ctx, model.CreateDesign{
		TaskID:  taskID,
		Content: content,
		Author:  author,
	})
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return designToRecord(d), nil
}

func (a *designsAdapter) get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("design Ref.ID is required")
	}
	d, err := a.svc.Get(ctx, op.Ref.ID)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return designToRecord(d), nil
}

func (a *designsAdapter) list(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := validateFilterFields(op.Filter, map[string]bool{
		"task_id": true,
		"status":  true,
	}); err != nil {
		return nil, err
	}
	taskID, err := filterEqString(op.Filter, "task_id")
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
	rows, err := a.svc.List(ctx, storage.DesignFilter{
		TaskID: taskID,
		Status: status,
		Limit:  op.Page.Limit,
		Offset: offset,
	})
	if err != nil {
		return nil, translateError(err)
	}
	out := make([]entity.Record, 0, len(rows))
	for i := range rows {
		out = append(out, designToRecord(&rows[i]))
	}
	return out, nil
}

func (a *designsAdapter) update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	if op.Ref.ID == "" {
		return entity.Record{}, errInvalidf("design Ref.ID is required")
	}
	upd, err := designUpdateFromData(op.Data)
	if err != nil {
		return entity.Record{}, err
	}
	expected, err := parseOCCToken(op.IfMatchVersion)
	if err != nil {
		return entity.Record{}, err
	}
	upd.ExpectedUpdatedAt = expected
	d, err := a.svc.Update(ctx, op.Ref.ID, upd)
	if err != nil {
		return entity.Record{}, translateError(err)
	}
	return designToRecord(d), nil
}

func designUpdateFromData(data map[string]any) (model.UpdateDesign, error) {
	content, err := payloadStringPtr(data, "content")
	if err != nil {
		return model.UpdateDesign{}, err
	}
	status, err := payloadStringPtr(data, "status")
	if err != nil {
		return model.UpdateDesign{}, err
	}
	approver, err := payloadStringPtr(data, "approver")
	if err != nil {
		return model.UpdateDesign{}, err
	}
	reviewedAt, err := payloadTimePtr(data, "reviewed_at")
	if err != nil {
		return model.UpdateDesign{}, err
	}
	return model.UpdateDesign{
		Content:    content,
		Status:     status,
		Approver:   approver,
		ReviewedAt: reviewedAt,
	}, nil
}

func (a *designsAdapter) validate(ctx context.Context, op entity.ValidationOp) (entity.ValidationResult, error) {
	switch op.Operation {
	case entity.ValidationOperationCreate:
		taskID, err := payloadString(op.Data, "task_id")
		if err != nil {
			return entity.ValidationResult{}, err
		}
		content, err := payloadString(op.Data, "content")
		if err != nil {
			return entity.ValidationResult{}, err
		}
		if err := a.svc.ValidateCreate(ctx, model.CreateDesign{TaskID: taskID, Content: content}); err != nil {
			return entity.ValidationResult{}, translateError(err)
		}
		return entity.ValidationResult{}, nil

	case entity.ValidationOperationUpdate:
		if op.Ref.ID == "" {
			return entity.ValidationResult{}, errInvalidf("design Ref.ID is required")
		}
		if _, err := a.currentForValidation(ctx, op.Ref.ID, op.IfMatchVersion); err != nil {
			return entity.ValidationResult{}, err
		}
		upd, err := designUpdateFromData(op.Data)
		if err != nil {
			return entity.ValidationResult{}, err
		}
		if err := a.svc.ValidateUpdate(ctx, op.Ref.ID, upd); err != nil {
			return entity.ValidationResult{}, translateError(err)
		}
		return entity.ValidationResult{}, nil

	case entity.ValidationOperationTransition:
		if op.Ref.ID == "" {
			return entity.ValidationResult{}, errInvalidf("design Ref.ID is required")
		}
		if op.Stage == "" {
			return entity.ValidationResult{}, errInvalidf("design transition stage is required")
		}
		if _, err := a.currentForValidation(ctx, op.Ref.ID, op.IfMatchVersion); err != nil {
			return entity.ValidationResult{}, err
		}
		status := string(op.Stage)
		upd := model.UpdateDesign{Status: &status}
		if approver, err := payloadStringPtr(op.Extras, "approver"); err != nil {
			return entity.ValidationResult{}, err
		} else {
			upd.Approver = approver
		}
		if reviewedAt, err := payloadTimePtr(op.Extras, "reviewed_at"); err != nil {
			return entity.ValidationResult{}, err
		} else {
			upd.ReviewedAt = reviewedAt
		}
		if err := a.svc.ValidateUpdate(ctx, op.Ref.ID, upd); err != nil {
			return entity.ValidationResult{}, translateError(err)
		}
		return entity.ValidationResult{}, nil

	case entity.ValidationOperationDelete:
		if op.Ref.ID == "" {
			return entity.ValidationResult{}, errInvalidf("design Ref.ID is required")
		}
		if _, err := a.currentForValidation(ctx, op.Ref.ID, op.IfMatchVersion); err != nil {
			return entity.ValidationResult{}, err
		}
		return entity.ValidationResult{}, nil

	default:
		return entity.ValidationResult{}, capUnsupported(KindDesign, "Validate("+string(op.Operation)+")")
	}
}

func (a *designsAdapter) currentForValidation(ctx context.Context, id string, token string) (*model.Design, error) {
	current, err := a.svc.Get(ctx, id)
	if err != nil {
		return nil, translateError(err)
	}
	expected, err := parseOCCToken(token)
	if err != nil {
		return nil, err
	}
	if expected != nil && !expected.Equal(current.UpdatedAt) {
		return nil, errConflictf("design %s version mismatch", id)
	}
	return current, nil
}

func (a *designsAdapter) delete(ctx context.Context, op entity.DeleteOp) error {
	if op.Ref.ID == "" {
		return errInvalidf("design Ref.ID is required")
	}
	return translateError(a.svc.Delete(ctx, op.Ref.ID))
}

func designToRecord(d *model.Design) entity.Record {
	if d == nil {
		return entity.Record{}
	}
	data := map[string]any{
		"id":         d.ID,
		"task_id":    d.TaskID,
		"content":    d.Content,
		"author":     d.Author,
		"status":     d.Status,
		"created_at": timeToAny(d.CreatedAt),
		"updated_at": timeToAny(d.UpdatedAt),
	}
	if d.ReviewedAt != nil {
		data["reviewed_at"] = timePtrToAny(d.ReviewedAt)
	}
	return entity.Record{
		Ref:       entity.Ref{Kind: KindDesign, ID: d.ID},
		Lifecycle: entity.LifecycleStage(d.Status),
		Version:   occToken(d.UpdatedAt),
		CreatedAt: d.CreatedAt,
		UpdatedAt: d.UpdatedAt,
		Data:      data,
	}
}
