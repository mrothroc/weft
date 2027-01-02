package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/internal/mcp"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskupdate"
)

// --- Project handlers ---

func (p *Plugin) registerProjectHandlers() {
	type projectParams struct {
		Action      string `json:"action"`
		ID          string `json:"id,omitempty"`
		ProjectID   string `json:"project_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
		Name        string `json:"name,omitempty"`
		Description string `json:"description,omitempty"`
		Status      string `json:"status,omitempty"`
		Priority    string `json:"priority,omitempty"`
		// ProcessName selects the per-project workflow process (e.g.
		// "software-engineering", "simple-pipeline", or a custom process from
		// .weft/process.yaml). Empty = use the global default process. An earlier
		// fix plumbed this through to model.CreateProject so per-project custom
		// workflows persist.
		ProcessName string `json:"process_name,omitempty"`
		Limit       int    `json:"limit,omitempty"`
		Offset      int    `json:"offset,omitempty"`
	}

	type updateProjectParams struct {
		ClearFields []string `json:"clear_fields,omitempty"`
		Action      string   `json:"action"`
		ID          string   `json:"id,omitempty"`
		ProjectID   string   `json:"project_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
		Name        *string  `json:"name,omitempty"`
		Description *string  `json:"description,omitempty"`
		Status      *string  `json:"status,omitempty"`
		Priority    *string  `json:"priority,omitempty"`
		// ProcessName: nil = unchanged; non-nil = overwrite (including empty
		// string which resets to "use global default process").
		ProcessName *string `json:"process_name,omitempty"`
	}

	registerHandler(p, "projects", "list", "project", func(ctx context.Context, req projectParams) (HandlerResult, error) {
		pg := parsePagination(req.Limit, req.Offset)
		status := req.Status
		if status == "" {
			status = "active"
		}
		projects, err := p.services.entity.Projects.List(ctx, storage.ProjectFilter{
			Status: status,
			Limit:  pg.Limit + 1, // fetch one extra to detect has_more
			Offset: pg.Offset,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return p.projectsListResult(ctx, projects, pg, req.Status)
	})

	registerHandler(p, "projects", "get", "project", func(ctx context.Context, req projectParams) (HandlerResult, error) {
		project, err := p.services.entity.Projects.Get(ctx, coalesceID(req.ProjectID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		return result(project), nil
	}, func(req projectParams) error {
		return requireFields(field("project_id", coalesceID(req.ProjectID, req.ID)))
	})

	registerHandler(p, "projects", "create", "project", func(ctx context.Context, req projectParams) (HandlerResult, error) {
		project, err := p.services.entity.Projects.Create(ctx, model.CreateProject{
			Name:        req.Name,
			Description: req.Description,
			ProcessName: req.ProcessName,
			Priority:    req.Priority,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return guidedResult(project, guide.ProjectCreateGuidance(project.ID, project.Name)), nil
	})

	registerHandler(p, "projects", "update", "project", func(ctx context.Context, req updateProjectParams) (HandlerResult, error) {
		if err := service.ApplyTextUpdate(req.ClearFields,
			service.UpdateTextField{Name: "name", Value: &req.Name},
			service.UpdateTextField{Name: "description", Value: &req.Description, Clearable: true},
		); err != nil {
			return HandlerResult{}, err
		}

		project, err := p.services.entity.Projects.Update(ctx, coalesceID(req.ProjectID, req.ID), model.UpdateProject{
			Name:        req.Name,
			Description: req.Description,
			Status:      req.Status,
			ProcessName: req.ProcessName,
			Priority:    req.Priority,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		service.LogTextClear(ctx, "project", project.ID, req.ClearFields)
		return result(project), nil
	}, func(req updateProjectParams) error {
		return requireFields(field("project_id", coalesceID(req.ProjectID, req.ID)))
	})

	registerHandler(p, "projects", "delete", "project", func(ctx context.Context, req projectParams) (HandlerResult, error) {
		if err := p.services.entity.Projects.Delete(ctx, coalesceID(req.ProjectID, req.ID)); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	}, func(req projectParams) error {
		return requireFields(field("project_id", coalesceID(req.ProjectID, req.ID)))
	})
}

// --- Task handlers ---

// workerLanesParam carries the host-injected, neutral execution-lane snapshot
// (see internal/mcp response decorator workerLanesArgKey="_worker_lanes"). It is
// a transport detail pushed host->plugin (the protocol is one-directional, so
// the plugin cannot pull worker info); handlers that surface worker-availability
// hints read it via workerLanes(). The underscore-prefixed key never collides
// with a user-facing argument. Embedded into the param shapes for tasks/release
// actions that can render the hint.
type workerLanesParam struct {
	WorkerLanes *mcp.WorkerLaneSnapshot `json:"_worker_lanes,omitempty"`
}

// workerLanes returns the host-injected lane snapshot, or the zero value (which
// reports Empty()==true) when the host did not inject one.
func (p workerLanesParam) workerLanes() mcp.WorkerLaneSnapshot {
	if p.WorkerLanes == nil {
		return mcp.WorkerLaneSnapshot{}
	}
	return *p.WorkerLanes
}

// taskParams is the shared input shape for non-update task actions. Action
// groups also accept narrower shapes (updateTaskParams, batchTaskParams,
// workLogParams) for actions whose semantics differ.
type legacyCompletionLockParams struct {
	TaskID         string `json:"task_id"`
	ExpectedHolder string `json:"expected_holder"`
	AgentID        string `json:"agent_id"`
	Operator       string `json:"operator"`
	Reason         string `json:"reason"`
}
type taskParams struct {
	Action              string          `json:"action"`
	ID                  string          `json:"id,omitempty"`
	TaskID              string          `json:"task_id,omitempty"` // alternate key accepted by lifecycle methods (task_id OR id)
	ProjectID           string          `json:"project_id,omitempty"`
	EpicID              string          `json:"epic_id,omitempty"`
	JourneyID           string          `json:"journey_id,omitempty"`
	ReleaseID           string          `json:"release_id,omitempty"`
	Name                string          `json:"name,omitempty"`
	Description         string          `json:"description,omitempty"`
	AcceptanceCriteria  string          `json:"acceptance_criteria,omitempty"`
	Status              string          `json:"status,omitempty"`
	Priority            string          `json:"priority,omitempty"`
	AssignedAgent       string          `json:"assigned_agent,omitempty"`
	AgentID             string          `json:"agent_id,omitempty"`
	DesignClearedBy     string          `json:"design_cleared_by,omitempty"`
	DesignClearedReason string          `json:"design_cleared_reason,omitempty"`
	Percentage          int             `json:"percentage,omitempty"`
	Notes               string          `json:"notes,omitempty"`
	Summary             string          `json:"summary,omitempty"`
	TargetStatus        json.RawMessage `json:"target_status,omitempty"`
	Reason              string          `json:"reason,omitempty"`
	Force               bool            `json:"force,omitempty"`
	NeedsDesign         bool            `json:"needs_design,omitempty"`
	EstimatedHours      float64         `json:"estimated_hours,omitempty"`
	Limit               int             `json:"limit,omitempty"`
	Offset              int             `json:"offset,omitempty"`
	workerLanesParam
}

type taskCreateParams struct {
	ReleaseAdditionApprovedBy json.RawMessage `json:"release_addition_approved_by,omitempty"`
	ReleaseAdditionReason     json.RawMessage `json:"release_addition_reason,omitempty"`
	taskParams
	taskWSJFParams
	AgentID *string `json:"agent_id,omitempty"`
}

type taskClaimParams struct {
	taskParams
	ClaimWaiverApprovedBy string `json:"claim_waiver_approved_by,omitempty"`
	ClaimWaiverReason     string `json:"claim_waiver_reason,omitempty"`
}

type taskClaimResult struct {
	*model.Task
	Authorship *service.ClaimAuthorshipSummary `json:"authorship,omitempty"`
}

// listStringArg returns the value for key, checking both the flat field on
// req and the nested filter object (if present). Nested filter takes lower
// priority: flat field wins.
func taskListStringArg(flat, nested string) string {
	if flat != "" {
		return flat
	}
	return nested
}

// effectiveTaskID returns the task ID from the request, preferring id over
// task_id. Lifecycle methods (claim, release, log_progress, complete) accept
// both field names for backward-compatibility with callers that use task_id.
func (req taskParams) effectiveTaskID() string {
	return coalesceID(req.TaskID, req.ID)
}

type updateTaskParams struct {
	ClearFields               []string        `json:"clear_fields,omitempty"`
	ReleaseAdditionApprovedBy json.RawMessage `json:"release_addition_approved_by,omitempty"`
	ReleaseAdditionReason     json.RawMessage `json:"release_addition_reason,omitempty"`
	taskWSJFParams
	ClearWSJF             bool                   `json:"clear_wsjf,omitempty"`
	Action                string                 `json:"action"`
	ID                    string                 `json:"id"`
	TaskID                string                 `json:"task_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
	Name                  *string                `json:"name,omitempty"`
	Description           *string                `json:"description,omitempty"`
	AcceptanceCriteria    *string                `json:"acceptance_criteria,omitempty"`
	Status                *string                `json:"status,omitempty"`
	Priority              *string                `json:"priority,omitempty"`
	AssignedAgent         *string                `json:"assigned_agent,omitempty"`
	ReleaseID             *string                `json:"release_id,omitempty"`
	NeedsDesign           *bool                  `json:"needs_design,omitempty"`
	EstimatedHours        *float64               `json:"estimated_hours,omitempty"`
	UpdateFields          *singleTaskUpdateInput `json:"update_fields,omitempty"`
	AgentID               string                 `json:"agent_id,omitempty"`
	Reason                string                 `json:"reason,omitempty"`
	Force                 bool                   `json:"force,omitempty"`
	DesignClearedBy       string                 `json:"design_cleared_by,omitempty"`
	DesignClearedReason   string                 `json:"design_cleared_reason,omitempty"`
	ClaimWaiverApprovedBy string                 `json:"claim_waiver_approved_by,omitempty"`
	ClaimWaiverReason     string                 `json:"claim_waiver_reason,omitempty"`
}

type batchTaskParams struct {
	Action       string                `json:"action"`
	Filter       model.BatchTaskFilter `json:"filter"`
	Update       *taskUpdateInput      `json:"update,omitempty"`
	UpdateFields *taskUpdateInput      `json:"update_fields,omitempty"`
	Force        bool                  `json:"force,omitempty"`
}

type workLogParams struct {
	Action    string `json:"action"`
	TaskID    string `json:"task_id,omitempty"`
	AgentName string `json:"agent_name,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Offset    int    `json:"offset,omitempty"`
}

func (p *Plugin) registerTaskHandlers() {
	p.registerTaskCRUDHandlers()
	p.registerTaskUpdateHandler()
	p.registerTaskLifecycleHandlers()
	p.registerTaskAuxHandlers()
}

func (p *Plugin) registerTaskCRUDHandlers() {
	registerHandler(p, "tasks", "list", "task", func(ctx context.Context, req scopedReadParams) (HandlerResult, error) {
		if err := validateTaskOrder(req.OrderBy); err != nil {
			return HandlerResult{}, err
		}
		pg := parsePagination(req.Limit, req.Offset)
		// Resolve filter fields from both flat top-level fields and the nested
		// filter object. Top-level (flat) fields take precedence; the nested
		// filter object is only consulted when the flat field is empty. This
		// mirrors the old listFilterStringArg behaviour from the embedded handler.
		var nested scopedTaskFilter
		if req.Filter != nil {
			nested = *req.Filter
		}
		projectID := req.ProjectID
		if projectID == nil {
			projectID = nested.ProjectID
		}
		resolved, scopeErr := p.resolveReadScope(ctx, projectID, req.AllProjects || nested.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		releaseID := taskListStringArg(req.ReleaseID, nested.ReleaseID)
		decorate := func(base HandlerResult) HandlerResult {
			return scopedReadResult(base, resolved, map[string]any{"epic_id": taskListStringArg(req.EpicID, nested.EpicID), "journey_id": taskListStringArg(req.JourneyID, nested.JourneyID), "status": taskListStringArg(req.Status, nested.Status), "priority": taskListStringArg(req.Priority, nested.Priority), "assigned_agent": taskListStringArg(req.AssignedAgent, nested.AssignedAgent), "release_id": releaseID})
		}

		tasks, err := p.services.entity.Tasks.List(ctx, storage.TaskFilter{
			ProjectIDs: resolvedProjects(resolved),
			OrderBy:    storage.TaskOrder(req.OrderBy),
			EpicID:     taskListStringArg(req.EpicID, nested.EpicID),
			JourneyID:  taskListStringArg(req.JourneyID, nested.JourneyID),
			ReleaseID:  releaseID,
			Status:     model.TaskStatus(taskListStringArg(req.Status, nested.Status)),
			Priority:   taskListStringArg(req.Priority, nested.Priority),
			AssignedTo: taskListStringArg(req.AssignedAgent, nested.AssignedAgent),
			Limit:      pg.Limit + 1, // fetch one extra to detect has_more
			Offset:     pg.Offset,
		})
		var isolation *sqlite.TaskIsolationError
		if err != nil && !errors.As(err, &isolation) {
			return HandlerResult{}, err
		}
		return packListPage(p, taskWSJFListRows(tasks), pg, func(rows []taskListWSJFRow, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
			if isolation == nil && releaseID != "" && len(rows) > 0 {
				if hint, ok := p.taskReleaseListHint(ctx, releaseID, resolvedProjects(resolved), page.Pagination.HasMore); ok {
					return decorate(taskListResult(guidedResult(page, hint), isolation))
				}
			}
			// The host supplies lane observations. The plugin supplies the release policy.
			if hint, ok := p.workerAvailableHint(ctx, releaseID, req.workerLanes()); ok {
				return decorate(taskListResult(guidedResult(page, hint), isolation))
			}
			return decorate(taskListResult(result(page), isolation))
		})
	})

	registerHandler(p, "tasks", "get", "task", func(ctx context.Context, req taskParams) (HandlerResult, error) {
		task, err := p.services.entity.Tasks.Get(ctx, req.effectiveTaskID())
		if err != nil {
			return HandlerResult{}, err
		}
		completedByRun, err := p.services.entity.Tasks.CompletedByRun(ctx, req.effectiveTaskID())
		if err != nil {
			return HandlerResult{}, err
		}
		task.CompletedByRun = completedByRun
		return result(taskForRead(*task)), nil
	}, func(req taskParams) error {
		return requireFields(field("task_id", req.effectiveTaskID()))
	})

	registerHandler(p, "tasks", "create", "task", func(ctx context.Context, req taskCreateParams) (HandlerResult, error) {
		score, err := req.edit("", false)
		if err != nil {
			return HandlerResult{}, err
		}
		if req.AgentID != nil {
			score.AgentID, score.AgentSupplied = *req.AgentID, true
		}
		approval, err := decodeReleaseAdditionApproval(req.ReleaseAdditionApprovedBy, req.ReleaseAdditionReason)
		if err != nil {
			return HandlerResult{}, err
		}
		task, err := p.services.entity.Tasks.Create(ctx, model.CreateTask{
			ProjectID:          req.ProjectID,
			EpicID:             req.EpicID,
			JourneyID:          req.JourneyID,
			ReleaseID:          req.ReleaseID,
			Title:              req.Name,
			Description:        req.Description,
			AcceptanceCriteria: req.AcceptanceCriteria,
			Priority:           req.Priority,
			AssignedTo:         req.AssignedAgent,
			NeedsDesign:        req.NeedsDesign,
			EstimatedHours:     req.EstimatedHours,
		}, service.WithTaskWSJF(score), service.WithReleaseAdditionApproval(approval))
		if err != nil {
			return HandlerResult{}, err
		}
		return guidedResult(task, guide.TaskCreateGuidance(task.ID, task.Title, req.NeedsDesign)), nil
	})

	registerHandler(p, "tasks", "delete", "task", func(ctx context.Context, req taskParams) (HandlerResult, error) {
		if err := p.services.entity.Tasks.Delete(ctx, req.effectiveTaskID()); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	}, func(req taskParams) error {
		return requireFields(field("task_id", req.effectiveTaskID()))
	})
}

// workerAvailableHint returns a worker-availability PatternGuidance (and true)
// when (a) a release ID is set, (b) that release is in_progress, and (c) the
// host pushed a non-empty execution-lane snapshot. Otherwise it returns false.
// A release-resolution error is non-fatal — the hint is simply skipped — so a
// transient store error never fails the underlying list.
func (p *Plugin) workerAvailableHint(ctx context.Context, releaseID string, lanes mcp.WorkerLaneSnapshot) (mcp.PatternGuidance, bool) {
	if releaseID == "" || lanes.Empty() {
		return mcp.PatternGuidance{}, false
	}
	rel, err := p.services.entity.Releases.Get(ctx, releaseID)
	if err != nil || rel == nil || rel.Status != "in_progress" {
		return mcp.PatternGuidance{}, false
	}
	return guide.WorkerAvailableHint(releaseID, rel.Name, lanes), true
}

// taskReleaseListHint uses the full release membership for both review readiness
// and started work. Guidance reads are best-effort.
func (p *Plugin) taskReleaseListHint(ctx context.Context, releaseID string, projectIDs []string, hasMore bool) (mcp.PatternGuidance, bool) {
	rel, err := p.services.entity.Releases.Get(ctx, releaseID)
	if err != nil || rel == nil || (projectIDs != nil && !slices.Contains(projectIDs, rel.ProjectID)) {
		return mcp.PatternGuidance{}, false
	}
	mayReview := !hasMore && rel.ReviewedAt == nil
	planned := rel.Status == string(model.ReleaseStatusPlanned)
	if !mayReview && !planned {
		return mcp.PatternGuidance{}, false
	}
	counts, err := p.services.entity.Tasks.CountReleaseTasksByStatus(ctx, releaseID)
	if err != nil {
		return mcp.PatternGuidance{}, false
	}
	if mayReview && len(counts) == 1 && counts[model.TaskStatusCompleted] > 0 {
		return guide.ReleaseReadyForReviewGuidance(releaseID, rel.Name), true
	}
	if planned {
		started := counts[model.TaskStatusClaimed]+counts[model.TaskStatusInProgress]+counts[model.TaskStatusCompleted] > 0
		return guide.ReleaseNotInProgressHint(&guide.ReleaseRef{ID: rel.ID, Name: rel.Name}, started)
	}
	return mcp.PatternGuidance{}, false
}

func (p *Plugin) registerTaskUpdateHandler() {
	registerHandler(p, "tasks", "update", "task", p.handleTaskUpdate, func(req updateTaskParams) error {
		return requireFields(field("task_id", coalesceID(req.TaskID, req.ID)))
	})
}

// handleTaskUpdate is the typed tasks.update handler. It is a named method
// (rather than an inline closure) so the in-process error contract — invalid
// inputs surface as model.ErrInvalid, verifiable via errors.Is before the
// registerHandler wrapper protocolizes the error for the wire — can be tested
// directly. The wire boundary (HandleRequest) maps model.ErrInvalid to a
// transport.ProtocolError with Code "INVALID_PARAMS".
func (p *Plugin) handleTaskUpdate(ctx context.Context, req updateTaskParams) (HandlerResult, error) {
	// Build neutral Fields from the typed updateTaskParams shape
	// and delegate to the shared resolver. The resolver enforces
	// precedence (top wins, nested fills gaps), needs_design /
	// status normalization, and clearable-field convention
	// uniformly for the live handler.
	top := taskupdate.Fields{
		Title:               req.Name,
		Description:         req.Description,
		AcceptanceCriteria:  req.AcceptanceCriteria,
		Status:              req.Status,
		Priority:            req.Priority,
		AssignedTo:          req.AssignedAgent,
		ReleaseID:           req.ReleaseID,
		NeedsDesign:         req.NeedsDesign,
		EstimatedHours:      req.EstimatedHours,
		WSJFUserValue:       req.WSJFUserValue,
		WSJFTimeCriticality: req.WSJFTimeCriticality,
		WSJFRiskReduction:   req.WSJFRiskReduction,
		WSJFJobSize:         req.WSJFJobSize,
	}
	var nested taskupdate.Fields
	if req.UpdateFields != nil {
		nf := req.UpdateFields
		if _, err := nf.edit("", false); err != nil {
			return HandlerResult{}, err
		}
		nested = taskupdate.Fields{
			Title:               nf.Title,
			Description:         nf.Description,
			AcceptanceCriteria:  nf.AcceptanceCriteria,
			Priority:            nf.Priority,
			AssignedTo:          nf.AssignedTo,
			ReleaseID:           nf.ReleaseID,
			NeedsDesign:         nf.NeedsDesign,
			EstimatedHours:      nf.EstimatedHours,
			WSJFUserValue:       nf.WSJFUserValue,
			WSJFTimeCriticality: nf.WSJFTimeCriticality,
			WSJFRiskReduction:   nf.WSJFRiskReduction,
			WSJFJobSize:         nf.WSJFJobSize,
		}
		if nf.Status != nil {
			s := string(*nf.Status)
			nested.Status = &s
		}
	}
	// This handler historically did not sanitize free-form
	// strings (the MCP tools-layer handleUpdate does). Pass nil
	// to preserve that behavior; if MCP-framing leakage ever
	// reaches this entry point we can wire the same sanitizer
	// from plugins/weft-local/internal/inputvalidator without
	// touching the resolver.
	if err := service.ApplyTextUpdate(req.ClearFields,
		service.UpdateTextField{Name: "name", Value: &top.Title, Nested: nested.Title},
		service.UpdateTextField{Name: "description", Value: &top.Description, Nested: nested.Description, Clearable: true},
		service.UpdateTextField{Name: "acceptance_criteria", Value: &top.AcceptanceCriteria, Nested: nested.AcceptanceCriteria, Clearable: true},
	); err != nil {
		return HandlerResult{}, err
	}
	resolved, err := taskupdate.Resolve(top, nested, nil)
	if err != nil {
		// taskupdate is model-neutral, so its sentinels
		// (ErrInvalidPriority, ErrStatusNeedsDesignConflict)
		// are not model.ErrInvalid. Wrap with the typed sentinel
		// at this boundary so callers can detect invalid-input
		// rejections via errors.Is(err, model.ErrInvalid) — the
		// same contract every other validation path here honors.
		return HandlerResult{}, fmt.Errorf("invalid update: %w: %w", model.ErrInvalid, err)
	}
	score, err := (taskWSJFParams{
		WSJFUserValue: resolved.WSJFUserValue, WSJFTimeCriticality: resolved.WSJFTimeCriticality,
		WSJFRiskReduction: resolved.WSJFRiskReduction, WSJFJobSize: resolved.WSJFJobSize,
	}).edit(req.AgentID, req.ClearWSJF)
	if err != nil {
		return HandlerResult{}, err
	}
	fields := service.TaskDataFields{
		Title:              resolved.Title,
		Description:        resolved.Description,
		AcceptanceCriteria: resolved.AcceptanceCriteria,
		Priority:           resolved.Priority,
		AssignedTo:         resolved.AssignedTo,
		ReleaseID:          resolved.ReleaseID,
		EstimatedHours:     resolved.EstimatedHours,
		WSJF:               score,
	}
	var status *model.TaskStatus
	if resolved.Status != nil {
		ts := model.TaskStatus(*resolved.Status)
		status = &ts
	}

	approval, err := decodeReleaseAdditionApproval(req.ReleaseAdditionApprovedBy, req.ReleaseAdditionReason)
	if err != nil {
		return HandlerResult{}, err
	}
	command := service.TaskUpdateCommand{
		Fields: fields, Status: status, Reason: req.Reason, Force: req.Force, ChangedBy: req.AgentID,
		ClearedFields:      req.ClearFields,
		ReleaseAddition:    approval,
		ReleaseClaimWaiver: &service.ReleaseClaimWaiver{ApprovedBy: req.ClaimWaiverApprovedBy, Reason: req.ClaimWaiverReason},
	}
	if status != nil && (strings.TrimSpace(req.DesignClearedBy) != "" || strings.TrimSpace(req.DesignClearedReason) != "") {
		command.DesignClear = &service.TaskDesignClear{Actor: req.DesignClearedBy, Reason: req.DesignClearedReason}
	}
	task, err := p.services.entity.Tasks.UpdateAndTransition(ctx, coalesceID(req.TaskID, req.ID), command)
	if err != nil {
		return HandlerResult{}, err
	}
	return result(task), nil
}

func (p *Plugin) registerTaskLifecycleHandlers() {
	registerHandler(p, "tasks", "claim", "task", func(ctx context.Context, req taskClaimParams) (HandlerResult, error) {
		taskID := req.effectiveTaskID()
		preClaim, _ := p.services.entity.Tasks.Get(ctx, taskID)
		receipt := &service.ClaimReceipt{}
		claimed, err := p.services.entity.Tasks.Claim(
			ctx,
			taskID,
			req.AgentID,
			service.WithClaimWaiver(service.ClaimWaiver{
				Actor: req.DesignClearedBy, Reason: req.DesignClearedReason,
			}),
			service.WithReleaseClaimWaiver(service.ReleaseClaimWaiver{ApprovedBy: req.ClaimWaiverApprovedBy, Reason: req.ClaimWaiverReason}),
			service.WithClaimReceipt(receipt),
		)
		if err != nil {
			return HandlerResult{}, err
		}
		guidance := guide.ClaimGuidance(claimed.ID, claimed.Title, req.AgentID)
		if preClaim != nil && preClaim.Status == model.TaskStatusNeedsDesign {
			guidance = guide.RevisionGuidance(claimed.ID, claimed.Title)
		}
		return guidedResult(taskClaimResult{Task: claimed, Authorship: receipt.Authorship}, guidance), nil
	})

	registerHandler(p, "tasks", "unlock_legacy_completion_lock", "task", func(ctx context.Context, req legacyCompletionLockParams) (HandlerResult, error) {
		task, err := p.services.entity.Tasks.UnlockLegacyCompletionLock(ctx, req.TaskID, req.ExpectedHolder, req.AgentID, req.Operator, req.Reason)
		if err != nil {
			return HandlerResult{}, err
		}
		return result(task), nil
	})

	registerHandler(p, "tasks", "release", "task", func(ctx context.Context, req taskParams) (HandlerResult, error) {
		task, err := p.services.entity.Tasks.Release(ctx, req.effectiveTaskID(), req.AgentID, req.Reason)
		if err != nil {
			return HandlerResult{}, err
		}
		return guidedResult(task, guide.ReleaseTaskGuidance(task.ID, task.Title, req.Reason)), nil
	})

	registerHandler(p, "tasks", "log_progress", "task", func(ctx context.Context, req taskParams) (HandlerResult, error) {
		task, err := p.services.entity.Tasks.LogProgress(ctx, req.effectiveTaskID(), req.AgentID, req.Percentage, req.Notes)
		if err != nil {
			return HandlerResult{}, err
		}
		return guidedResult(task, guide.ProgressGuidance(task.ID, task.Title, req.Percentage, req.AgentID)), nil
	})

	registerHandler(p, "tasks", "complete", "task", func(ctx context.Context, req taskParams) (HandlerResult, error) {
		var command service.TaskCompletionCommand
		if req.TargetStatus != nil && string(req.TargetStatus) != "null" {
			var target string
			if err := json.Unmarshal(req.TargetStatus, &target); err != nil || isBlank(target) {
				return HandlerResult{}, invalidParams("target_status must be a nonblank string")
			}
			command.TargetStatus = &target
		}
		task, err := p.services.entity.Tasks.CompleteTo(ctx, req.effectiveTaskID(), req.AgentID, req.Summary, command)
		if err != nil {
			return HandlerResult{}, err
		}
		return guidedResult(task, guide.CompletionGuidance(task.ProjectID, task.Title, req.Summary, req.AgentID)), nil
	})
}

func (p *Plugin) registerTaskAuxHandlers() {
	registerHandler(p, "tasks", "batch", "task", func(ctx context.Context, req batchTaskParams) (HandlerResult, error) {
		update := batchTaskFields(req.Update, req.UpdateFields)
		count, err := p.services.entity.Tasks.BatchUpdate(ctx, req.Filter, update, req.Force)
		if err != nil {
			return HandlerResult{}, err
		}
		return result(map[string]int{"updated": count}), nil
	}, func(req batchTaskParams) error {
		// The schema requires `filter`; the update payload is one-of, which the
		// flat `required` list cannot express, so the handler owns the rule.
		// `update_fields` is the advertised spelling; `update` is the legacy
		// alias and is still consumed. Presence is plain pointer presence, so an
		// explicit null is absent while {} is present, matching the dispatch
		// check's object semantics.
		if req.UpdateFields == nil && req.Update == nil {
			return invalidParams("missing required field: update_fields")
		}
		return nil
	})

	registerHandler(p, "tasks", "list_work_logs", "work_log", func(ctx context.Context, req workLogParams) (HandlerResult, error) {
		pg := parsePagination(req.Limit, req.Offset)
		logs, err := p.services.entity.Tasks.ListWorkLogs(ctx, storage.WorkLogFilter{
			TaskID:    req.TaskID,
			AgentName: req.AgentName,
			Limit:     pg.Limit,
			Offset:    pg.Offset,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return packListPage(p, logs, pg, func(_ []model.WorkLog, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
			return result(page.Items) // Preserve the bare array.
		})
	})

	p.registerTaskStatusHistoryHandler()
	p.registerTaskGateEvaluationsHandler()
	p.registerQueueReadHandler()
}

// --- Release handlers ---

type releaseParams struct {
	Action      string    `json:"action"`
	ID          string    `json:"id,omitempty"`
	ReleaseID   string    `json:"release_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
	ProjectID   string    `json:"project_id,omitempty"`
	Name        string    `json:"name,omitempty"`
	Description string    `json:"description,omitempty"`
	Status      string    `json:"status,omitempty"`
	Label       string    `json:"label,omitempty"`
	Labels      labelList `json:"labels,omitempty"`
	Limit       int       `json:"limit,omitempty"`
	Offset      int       `json:"offset,omitempty"`
	workerLanesParam
}

type updateReleaseParams struct {
	ClearFields []string   `json:"clear_fields,omitempty"`
	Action      string     `json:"action"`
	ID          string     `json:"id"`
	ReleaseID   string     `json:"release_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
	Name        *string    `json:"name,omitempty"`
	Desc        *string    `json:"description,omitempty"`
	Status      *string    `json:"status,omitempty"`
	ProjectID   *string    `json:"project_id,omitempty"`
	Labels      *labelList `json:"labels,omitempty"`

	// Operator-side bypass intent for status transitions. Mirrors the
	// explicit fields on the storage-protocol update-release envelope
	// (embeddedstorage.releaseUpdateRequest). Previously these arguments
	// were silently DROPPED on this path; they now flow to
	// ReleaseService.Update as an explicit service.ReleaseTransitionIntent,
	// which enforces the fail-closed bare-force rule and audit-logs
	// explicit bypass intent.
	Force               bool            `json:"force,omitempty"`
	AllowSkipCodeReview bool            `json:"allow_skip_code_review,omitempty"`
	Operator            string          `json:"operator,omitempty"`
	BypassReason        string          `json:"bypass_reason,omitempty"`
	CodeReviewDeferrals json.RawMessage `json:"code_review_deferrals,omitempty"`
	workerLanesParam
}

func (req updateReleaseParams) transitionIntent() (service.ReleaseTransitionIntent, error) {
	deferrals, err := releasecode.DecodeDeferrals(req.CodeReviewDeferrals)
	if err != nil {
		return service.ReleaseTransitionIntent{}, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	}
	return service.ReleaseTransitionIntent{
		Force: req.Force, AllowSkipCodeReview: req.AllowSkipCodeReview,
		Operator: req.Operator, Reason: req.BypassReason, Deferrals: deferrals,
	}, nil
}

func (p *Plugin) registerReleaseHandlers() {
	p.registerReleaseCRUDHandlers()
	p.registerReleaseSuggest()
	p.registerReleaseArchiveHandlers()
}

func (p *Plugin) registerReleaseCRUDHandlers() {
	registerHandler(p, "releases", "list", "release", func(ctx context.Context, req scopedReadParams) (HandlerResult, error) {
		resolved, scopeErr := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		pg := parsePagination(req.Limit, req.Offset)
		decorate := func(base HandlerResult) HandlerResult {
			return scopedReadResult(base, resolved, map[string]any{"status": req.Status, "label": req.Label, "include_archived": req.AllStatuses || req.Status != ""})
		}

		releases, err := p.services.entity.Releases.List(ctx, storage.ReleaseFilter{
			ProjectIDs:      resolvedProjects(resolved),
			Status:          req.Status,
			Label:           req.Label,
			IncludeArchived: req.AllStatuses,
			Limit:           pg.Limit + 1, // fetch one extra to detect has_more
			Offset:          pg.Offset,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return packListPage(p, releases, pg, func(rows []model.Release, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
			if guidance, ok := guide.UnreviewedDeployedReleaseHint(unreviewedDeployedReleaseRefs(rows)); ok {
				return decorate(guidedResult(page, guidance))
			}
			return decorate(result(page))
		})
	})

	registerHandler(p, "releases", "get", "release", func(ctx context.Context, req releaseParams) (HandlerResult, error) {
		release, err := p.services.entity.Releases.Get(ctx, coalesceID(req.ReleaseID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		tasks, err := p.services.entity.Tasks.List(ctx, storage.TaskFilter{ReleaseID: release.ID, OrderBy: storage.TaskOrderWSJF})
		if err != nil {
			return HandlerResult{}, fmt.Errorf("getting release tasks: %w", err)
		}
		codeReview, err := p.buildReleaseCodeReview(ctx, release.ID)
		if err != nil {
			return HandlerResult{}, fmt.Errorf("building release code review view: %w", err)
		}
		return result(releaseWithCodeReview{
			releaseWithTaskScores: releaseWithTaskScores{Release: release, TaskScores: releaseTaskScores(tasks)},
			CodeReview:            codeReview,
		}), nil
	}, func(req releaseParams) error {
		return requireFields(field("release_id", coalesceID(req.ReleaseID, req.ID)))
	})

	registerHandler(p, "releases", "create", "release", func(ctx context.Context, req releaseParams) (HandlerResult, error) {
		release, err := p.services.entity.Releases.Create(ctx, model.CreateRelease{
			ProjectID:   req.ProjectID,
			Name:        req.Name,
			Description: req.Description,
			Status:      req.Status,
			Labels:      []string(req.Labels),
		})
		if err != nil {
			return HandlerResult{}, err
		}
		// Emit release guidance, surfacing execution-lane availability when the
		// created release is in_progress and the host pushed a non-empty
		// snapshot. The guidance builder renders lanes only for the in_progress
		// status; a planned create therefore carries no lane text.
		guidance := guide.ReleaseCreateGuidance(release.ID, release.Name, release.Status, release.Labels, req.workerLanes())
		return guidedResult(release, guidance), nil
	})

	registerHandler(p, "releases", "update", "release", func(ctx context.Context, req updateReleaseParams) (HandlerResult, error) {
		if err := service.ApplyTextUpdate(req.ClearFields,
			service.UpdateTextField{Name: "name", Value: &req.Name},
			service.UpdateTextField{Name: "description", Value: &req.Desc, Clearable: true},
		); err != nil {
			return HandlerResult{}, err
		}

		var updOpts []service.ReleaseUpdateOption
		intent, err := req.transitionIntent()
		if err != nil {
			return HandlerResult{}, err
		}
		if !intent.IsZero() {
			updOpts = append(updOpts, service.WithTransitionIntent(intent))
		}
		release, err := p.services.entity.Releases.Update(ctx, coalesceID(req.ReleaseID, req.ID), model.UpdateRelease{
			Name:        req.Name,
			Description: req.Desc,
			Status:      req.Status,
			ProjectID:   req.ProjectID,
			Labels:      req.Labels.slicePtr(),
		}, updOpts...)
		if err != nil {
			return HandlerResult{}, err
		}
		service.LogTextClear(ctx, "release", release.ID, req.ClearFields)
		// When the status was changed, emit status guidance, surfacing
		// execution-lane availability for an in_progress transition when the
		// host pushed a non-empty snapshot.
		if req.Status != nil {
			guidance := guide.ReleaseStatusGuidance(release.ID, release.Name, release.Status, req.workerLanes())
			return guidedResult(release, guidance), nil
		}
		return result(release), nil
	}, func(req updateReleaseParams) error {
		return requireFields(field("release_id", coalesceID(req.ReleaseID, req.ID)))
	})

	registerHandler(p, "releases", "delete", "release", func(ctx context.Context, req releaseParams) (HandlerResult, error) {
		if err := p.services.entity.Releases.Delete(ctx, coalesceID(req.ReleaseID, req.ID)); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	}, func(req releaseParams) error {
		return requireFields(field("release_id", coalesceID(req.ReleaseID, req.ID)))
	})
}

func unreviewedDeployedReleaseRefs(releases []model.Release) []guide.ReleaseRef {
	refs := make([]guide.ReleaseRef, 0)
	for _, release := range releases {
		if release.Status == string(model.ReleaseStatusDeployed) && release.ReviewedAt == nil {
			refs = append(refs, guide.ReleaseRef{ID: release.ID, Name: release.Name})
		}
	}
	return refs
}

func (p *Plugin) registerReleaseArchiveHandlers() {
	registerHandler(p, "releases", "archive", "release", func(ctx context.Context, req releaseParams) (HandlerResult, error) {
		release, err := p.services.entity.Releases.Archive(ctx, coalesceID(req.ReleaseID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		return result(release), nil
	}, func(req releaseParams) error {
		return requireFields(field("release_id", coalesceID(req.ReleaseID, req.ID)))
	})

	registerHandler(p, "releases", "unarchive", "release", func(ctx context.Context, req releaseParams) (HandlerResult, error) {
		release, err := p.services.entity.Releases.Unarchive(ctx, coalesceID(req.ReleaseID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		return result(release), nil
	}, func(req releaseParams) error {
		return requireFields(field("release_id", coalesceID(req.ReleaseID, req.ID)))
	})
}

// --- Epic handlers ---

func (p *Plugin) registerEpicHandlers() {
	type epicParams struct {
		Action             string     `json:"action"`
		ID                 string     `json:"id,omitempty"`
		EpicID             string     `json:"epic_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
		ProjectID          string     `json:"project_id,omitempty"`
		Name               string     `json:"name,omitempty"`
		Description        string     `json:"description,omitempty"`
		Status             string     `json:"status,omitempty"`
		AcceptanceCriteria string     `json:"acceptance_criteria,omitempty"`
		Priority           int        `json:"priority,omitempty"`
		DueDate            *time.Time `json:"due_date,omitempty"`
		Limit              int        `json:"limit,omitempty"`
		Offset             int        `json:"offset,omitempty"`
	}

	type updateEpicParams struct {
		ClearFields        []string   `json:"clear_fields,omitempty"`
		Action             string     `json:"action"`
		ID                 string     `json:"id"`
		EpicID             string     `json:"epic_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
		Name               *string    `json:"name,omitempty"`
		Description        *string    `json:"description,omitempty"`
		Status             *string    `json:"status,omitempty"`
		AcceptanceCriteria *string    `json:"acceptance_criteria,omitempty"`
		Priority           *int       `json:"priority,omitempty"`
		DueDate            *time.Time `json:"due_date,omitempty"`
	}

	registerHandler(p, "epics", "list", "epic", func(ctx context.Context, req scopedReadParams) (HandlerResult, error) {
		resolved, scopeErr := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		pg := parsePagination(req.Limit, req.Offset)
		epics, err := p.services.entity.Epics.List(ctx, storage.EpicFilter{
			ProjectIDs: resolvedProjects(resolved),
			Status:     req.Status,
			Limit:      pg.Limit + 1, // fetch one extra to detect has_more
			Offset:     pg.Offset,
		})
		return scopedPage(p, epics, err, pg, resolved, map[string]any{"status": req.Status})
	})

	registerHandler(p, "epics", "get", "epic", func(ctx context.Context, req epicParams) (HandlerResult, error) {
		epic, err := p.services.entity.Epics.Get(ctx, coalesceID(req.EpicID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		return result(epic), nil
	}, func(req epicParams) error {
		return requireFields(field("epic_id", coalesceID(req.EpicID, req.ID)))
	})

	registerHandler(p, "epics", "create", "epic", func(ctx context.Context, req epicParams) (HandlerResult, error) {
		epic, err := p.services.entity.Epics.Create(ctx, model.CreateEpic{
			ProjectID:          req.ProjectID,
			Name:               req.Name,
			Description:        req.Description,
			Priority:           req.Priority,
			DueDate:            req.DueDate,
			AcceptanceCriteria: req.AcceptanceCriteria,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return guidedResult(epic, guide.EpicCreateGuidance(epic.ID, epic.Name)), nil
	})

	registerHandler(p, "epics", "update", "epic", func(ctx context.Context, req updateEpicParams) (HandlerResult, error) {
		if err := service.ApplyTextUpdate(req.ClearFields,
			service.UpdateTextField{Name: "name", Value: &req.Name},
			service.UpdateTextField{Name: "description", Value: &req.Description, Clearable: true},
			service.UpdateTextField{Name: "acceptance_criteria", Value: &req.AcceptanceCriteria, Clearable: true},
		); err != nil {
			return HandlerResult{}, err
		}

		upd := model.UpdateEpic{
			Name:               req.Name,
			Description:        req.Description,
			Status:             req.Status,
			AcceptanceCriteria: req.AcceptanceCriteria,
			Priority:           req.Priority,
		}
		if req.DueDate != nil {
			upd.DueDate = &req.DueDate
		}
		epic, err := p.services.entity.Epics.Update(ctx, coalesceID(req.EpicID, req.ID), upd)
		if err != nil {
			return HandlerResult{}, err
		}
		service.LogTextClear(ctx, "epic", epic.ID, req.ClearFields)
		return result(epic), nil
	}, func(req updateEpicParams) error {
		return requireFields(field("epic_id", coalesceID(req.EpicID, req.ID)))
	})

	registerHandler(p, "epics", "delete", "epic", func(ctx context.Context, req epicParams) (HandlerResult, error) {
		if err := p.services.entity.Epics.Delete(ctx, coalesceID(req.EpicID, req.ID)); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	}, func(req epicParams) error {
		return requireFields(field("epic_id", coalesceID(req.EpicID, req.ID)))
	})
}

// Design handlers (designParams/updateDesignParams + register*/persist*/
// addLatest*/designResultMap) live in handlers_design.go.

// registerTaskDepHandlers and registerReleaseDepHandlers are in handlers_deps.go.
