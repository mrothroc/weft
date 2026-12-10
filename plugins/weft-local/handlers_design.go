package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/provenance"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	designadapter "wefthq.dev/weft/plugins/weft-local/internal/shareddesigns"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

// --- Design handlers ---

// designSectionParams carries the six canonical design sections that
// plugins/weft-local/schemas/designs.json advertises on create, store AND
// update.
type designSectionParams struct {
	ProblemAnalysis    string `json:"problem_analysis,omitempty"`
	ProposedSolution   string `json:"proposed_solution,omitempty"`
	TechnicalDecisions string `json:"technical_decisions,omitempty"`
	ImplementationPlan string `json:"implementation_plan,omitempty"`
	TestingStrategy    string `json:"testing_strategy,omitempty"`
	RiskAssessment     string `json:"risk_assessment,omitempty"`
}

// sections renders the supplied sections as the section map the shared designs
// handler assembles. Sections that are empty (or whitespace) are omitted
// entirely before assembly.
//
// Keys are the canonical section names from sharedhandlers/designs; the guard
// test pins that this map's key set equals shareddesigns.CanonicalSections().
func (s designSectionParams) sections() map[string]string {
	out := make(map[string]string, 6)
	for key, value := range map[string]string{
		"problem_analysis":    s.ProblemAnalysis,
		"proposed_solution":   s.ProposedSolution,
		"technical_decisions": s.TechnicalDecisions,
		"implementation_plan": s.ImplementationPlan,
		"testing_strategy":    s.TestingStrategy,
		"risk_assessment":     s.RiskAssessment,
	} {
		if strings.TrimSpace(value) != "" {
			out[key] = value
		}
	}
	return out
}

type designParams struct {
	Action    string `json:"action"`
	ID        string `json:"id,omitempty"`
	DesignID  string `json:"design_id,omitempty"` // canonical id flag for get/update/delete; legacy `id` accepted via coalesceID
	TaskID    string `json:"task_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	Status    string `json:"status,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Async     bool   `json:"async,omitempty"`
	Cursor    int    `json:"cursor,omitempty"`
	// Embedded anonymously so encoding/json flattens the six section
	// properties to the top level, matching the schema.
	designSectionParams
}

type updateDesignParams struct {
	Action         string  `json:"action"`
	ID             string  `json:"id"`
	DesignID       string  `json:"design_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
	Status         *string `json:"status,omitempty"`
	Approver       *string `json:"approver,omitempty"`
	OverrideReason *string `json:"override_reason,omitempty"`
	designSectionParams
}

func (p *Plugin) registerDesignHandlers() {
	p.registerDesignCRUDHandlers()
	p.registerDesignReviewHandlers()
	p.registerDesignAttestationHandler()
}

func (p *Plugin) registerDesignCRUDHandlers() {
	registerHandler(p, "designs", "list", "design", func(ctx context.Context, req scopedReadParams) (HandlerResult, error) {
		resolved, scopeErr := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if scopeErr != nil {
			return HandlerResult{}, scopeErr
		}
		pg := parsePagination(req.Limit, req.Offset)
		designs, err := p.services.workflow.Designs.List(ctx, storage.DesignFilter{
			ProjectIDs: resolvedProjects(resolved),
			TaskID:     req.TaskID,
			Status:     req.Status,
			Limit:      pg.Limit + 1, // fetch one extra to detect has_more
			Offset:     pg.Offset,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		items := make([]map[string]any, 0, len(designs))
		for i := range designs {
			view, err := p.designApprovalView(ctx, &designs[i])
			if err != nil {
				return HandlerResult{}, err
			}
			items = append(items, view)
		}
		return scopedPage(p, items, nil, pg, resolved, map[string]any{"task_id": req.TaskID, "status": req.Status})
	})

	registerHandler(p, "designs", "get", "design", func(ctx context.Context, req designParams) (HandlerResult, error) {
		design, err := p.services.workflow.Designs.Get(ctx, coalesceID(req.DesignID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		view, err := p.designApprovalView(ctx, design)
		if err != nil {
			return HandlerResult{}, err
		}
		return result(view), nil
	}, func(req designParams) error {
		return requireFields(field("design_id", coalesceID(req.DesignID, req.ID)))
	})

	registerHandler(p, "designs", "get_by_task", "design", func(ctx context.Context, req designParams) (HandlerResult, error) {
		design, err := p.services.workflow.Designs.GetByTaskID(ctx, req.TaskID)
		if err != nil {
			return HandlerResult{}, err
		}
		resp := designResultMap(design)
		p.addLatestDesignReviewResult(ctx, resp, design.TaskID)
		if err := p.addDesignApprovalReadback(ctx, resp, design); err != nil {
			return HandlerResult{}, err
		}
		return result(resp), nil
	})

	createDesign := func(ctx context.Context, req designParams) (HandlerResult, error) {
		// Author precedence is explicit agent_id, then the target task's current
		// claimant. The task read must happen before DesignService.Create
		// auto-transitions and clears the claim.
		author := strings.TrimSpace(req.AgentID)
		if author == "" {
			task, taskErr := p.services.entity.Tasks.Get(ctx, req.TaskID)
			if taskErr != nil {
				slog.Warn("failed to resolve design author from task claimant", "task_id", req.TaskID, "error", taskErr)
			} else {
				author = strings.TrimSpace(task.ClaimedBy)
			}
		}
		if author == "" {
			return HandlerResult{}, invalidParams(
				"cannot record design authorship for task %s: no agent_id was supplied and the task is not claimed. "+
					"Claim the task first (tasks action=claim task_id=%q agent_id=<agent_id>), or pass agent_id explicitly. "+
					"Authorship is what lets weft verify that the agent implementing a design is the agent that wrote it.",
				req.TaskID, req.TaskID,
			)
		}

		// The shared handler assembles sections. The local service persists the
		// design and applies the task's design_ready transition.
		var created *model.Design
		sharedHandler := designadapter.New(designadapter.LocalDeps{
			CreateFunc: func(ctx context.Context, cp model.CreateDesign) (*model.Design, error) {
				design, createErr := p.services.workflow.Designs.Create(ctx, cp)
				created = design
				return design, createErr
			},
		})
		if _, err := sharedHandler.Create(ctx, shareddesigns.CreateParams{
			TaskID:   req.TaskID,
			Author:   author,
			Sections: req.sections(),
		}); err != nil {
			return HandlerResult{}, designSharedError(err)
		}
		return guidedResult(created, guide.DesignCreateGuidance(created.TaskID)), nil
	}
	registerHandler(p, "designs", "create", "design", createDesign)
	registerHandler(p, "designs", "store", "design", createDesign)

	registerHandler(p, "designs", "update", "design", func(ctx context.Context, req updateDesignParams) (HandlerResult, error) {
		id := coalesceID(req.DesignID, req.ID)
		if req.Status != nil && *req.Status == string(model.DesignStatusApproved) {
			if len(req.sections()) != 0 {
				return HandlerResult{}, invalidParams("content replacement cannot approve a design. %s", designapproval.Guidance("<task-id>", id))
			}
			approved, err := p.services.workflow.DesignAttestations.ApproveByOperator(ctx, id, stringOrEmpty(req.Approver), stringOrEmpty(req.OverrideReason))
			if err != nil {
				return HandlerResult{}, err
			}
			view := designResultMap(approved.Design)
			writeApprovalFields(view, approved.Approval)
			return result(view), nil
		}
		if req.Approver != nil || req.OverrideReason != nil {
			return HandlerResult{}, invalidParams("approver and override_reason are only accepted for status=approved")
		}
		// Update advertises the same six sections as
		// create/store (schema oneOf/5), so it must accept them too -- landing
		// create and leaving update advertising a dead parameter would move the
		// defect, not close it. Assembly goes through the SAME shared
		// AssembleSections that create uses, so the two paths cannot drift in
		// how a section becomes stored content.
		var content *string
		if sections := req.sections(); len(sections) > 0 {
			assembled := shareddesigns.AssembleSections(sections, designadapter.InputValidatorStripper{})
			if strings.TrimSpace(assembled) == "" {
				return HandlerResult{}, emptyDesignSectionsError()
			}
			content = &assembled
		}
		design, err := p.services.workflow.Designs.Update(ctx, id, model.UpdateDesign{Content: content, Status: req.Status})
		if err != nil {
			return HandlerResult{}, err
		}
		view, err := p.designApprovalView(ctx, design)
		if err != nil {
			return HandlerResult{}, err
		}
		return result(view), nil
	}, func(req updateDesignParams) error {
		return requireFields(field("design_id", coalesceID(req.DesignID, req.ID)))
	})

	registerHandler(p, "designs", "delete", "design", func(ctx context.Context, req designParams) (HandlerResult, error) {
		if err := p.services.workflow.Designs.Delete(ctx, coalesceID(req.DesignID, req.ID)); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	}, func(req designParams) error {
		return requireFields(field("design_id", coalesceID(req.DesignID, req.ID)))
	})
}

func (p *Plugin) registerDesignReviewHandlers() {
	registerHandler(p, "designs", "review", "design", func(ctx context.Context, req designParams) (HandlerResult, error) {
		// designs.review accepts task_id (canonical) to find the design. The
		// canonical design_id flag and its legacy `id` alias are also accepted for a
		// direct design lookup; task_id takes priority when supplied. The validator
		// below ensures at least one lookup is present, and coalesceConsistentID
		// refuses a design_id/id disagreement rather than silently picking one.
		taskID := req.TaskID
		designID, err := coalesceConsistentID("design_id", req.DesignID, req.ID)
		if err != nil {
			return HandlerResult{}, err
		}
		var design *model.Design
		if taskID != "" {
			design, err = p.services.workflow.Designs.GetByTaskID(ctx, taskID)
		} else {
			design, err = p.services.workflow.Designs.Get(ctx, designID)
			if design != nil {
				taskID = design.TaskID
			}
		}
		if err != nil {
			return HandlerResult{}, err
		}

		task, err := p.services.entity.Tasks.Get(ctx, taskID)
		if err != nil {
			return HandlerResult{}, err
		}
		// Build the structural-gate input from the design content (supports both
		// XML-tagged sections and JSON design_document payloads).
		input := designgate.DesignInput{
			Document:  designgate.ParseSections(design.Content),
			TaskID:    taskID,
			ProjectID: task.ProjectID,
		}

		pipeline := designgate.NewDesignReviewPipeline("local", p.services.knowledge.Knowledge.SearchDesignDecisions)
		reviewResult, err := pipeline.Run(ctx, input)
		// An unavailable check is evidence for this attempt. Persist it so an
		// earlier passing receipt cannot authorize a new attestation.
		if err != nil && (ctx.Err() != nil || reviewResult == nil) {
			return HandlerResult{}, fmt.Errorf("design review pipeline failed: %w", err)
		}

		receiptRow, err := p.persistDesignReviewResult(ctx, design, reviewResult)
		if err != nil {
			return HandlerResult{}, err
		}

		sourceInfo := provenance.NormalizeSource(reviewResult.Source, "design_review")
		resp := map[string]any{
			"structural_review_id": receiptRow.ID,
			"design_revision":      model.DesignRevision{ContentSHA: pluginreview.DesignContentSHA(design.Content), DesignUpdatedAt: timefmt.Format(design.UpdatedAt)},
			"design_id":            design.ID,
			"task_id":              taskID,
			"status":               reviewResult.Status(),
			"review_scope":         reviewResult.ReviewScope,
			"review_method":        reviewResult.ReviewMethod,
			"checks_run":           reviewResult.ChecksRun,
			"check_results":        reviewResult.CheckResults,
			"content_evaluated":    false,
			"approval_required":    true,
			"status_transition":    nil,
			"findings_count":       len(reviewResult.Findings),

			"unable_to_evaluate": reviewResult.UnableToEvaluate,
			"disposition":        reviewResult.Disposition,
			"findings":           reviewResult.Findings,
			"limitations":        reviewResult.Limitations,
			"unevaluated":        reviewResult.Unevaluated,
			"summary":            reviewResult.Summary,
			"source":             sourceInfo.Source,
			"review_source":      sourceInfo,
			"provider":           sourceInfo.Provider,
			"mode":               sourceInfo.Mode,
			"trust":              sourceInfo.Trust,
			"review_kind":        sourceInfo.ReviewKind,
			"plugin_source":      "weft-local",
		}
		// When the caller opted into --async, return the synchronous result
		// wrapped in the async envelope (fresh session_id + done=true) so the
		// CLI/agent gets the same response shape a cloud review provider emits.
		if req.Async {
			resp = wrapAsyncReview("design_review", resp)
		}
		if reviewResult.Disposition != pluginreview.StructuralPreconditionPassed {
			return result(resp), nil
		}
		return guidedResult(resp, guide.DesignReviewGuidance(taskID, receiptRow.ID)), nil
	}, func(req designParams) error {
		// Either task_id or a design id is required (task_id is canonical). The
		// flat schema `required` list cannot express "one of these", so the handler
		// owns the rule. The canonical design_id flag and its legacy `id` alias
		// both name a DESIGN id looked up with Designs.Get.
		if isBlank(req.TaskID) && isBlank(req.DesignID) && isBlank(req.ID) {
			return invalidParams("missing required field: design_id, id, or task_id")
		}
		return nil
	})

	registerHandler(p, "designs", "status", "design", func(ctx context.Context, req designParams) (HandlerResult, error) {
		// Async review-session poll: when a session_id is supplied without an
		// id/task_id, this is a review-status poll (weft designs status
		// --session-id ...), not a design lookup. weft-local reviews are
		// synchronous, so return the terminal status envelope for the session.
		designID, err := coalesceConsistentID("design_id", req.DesignID, req.ID)
		if err != nil {
			return HandlerResult{}, err
		}
		if req.SessionID != "" && designID == "" && req.TaskID == "" {
			poll := localReviewStatus(req.SessionID, req.Cursor)
			poll["status_transition"] = nil
			poll["approval_required"] = true
			poll["content_evaluated"] = false
			return result(poll), nil
		}
		var design *model.Design
		if designID != "" {
			design, err = p.services.workflow.Designs.Get(ctx, designID)
		} else {
			design, err = p.services.workflow.Designs.GetByTaskID(ctx, req.TaskID)
		}
		if err != nil {
			return HandlerResult{}, err
		}
		resp := map[string]any{
			"design_id": design.ID,
			"task_id":   design.TaskID,
			"status":    design.Status,
		}
		p.addLatestDesignReviewResult(ctx, resp, design.TaskID)
		if err := p.addDesignApprovalReadback(ctx, resp, design); err != nil {
			return HandlerResult{}, err
		}
		return result(resp), nil
	}, func(req designParams) error {
		// A session_id alone is valid: it selects the async review-session poll
		// branch above. Otherwise a design lookup needs a task_id or a design id.
		// The flat schema `required` list cannot express "one of these", so the
		// handler owns the rule.
		if isBlank(req.DesignID) && isBlank(req.ID) && isBlank(req.TaskID) && isBlank(req.SessionID) {
			return invalidParams("missing required field: design_id, id, task_id, or session_id")
		}
		return nil
	})
}

func (p *Plugin) persistDesignReviewResult(ctx context.Context, design *model.Design, reviewResult *pluginreview.StructuralDesignReviewResult) (*model.ReviewResult, error) {
	recorder := pluginservice.NewReviewResultService(p.services.workflow.Designs.ReviewResultStore())
	return recorder.RecordStructuralDesignReview(ctx, design, reviewResult)
}

func (p *Plugin) addLatestDesignReviewResult(ctx context.Context, resp map[string]any, taskID string) {
	store := p.services.workflow.Designs.ReviewResultStore()
	if store == nil {
		return
	}
	results, err := store.ListReviewResults(ctx, storage.ReviewResultFilter{
		TaskID:     taskID,
		ReviewType: model.ReviewTypeDesign,
		Limit:      1,
	})
	if err != nil {
		slog.Warn("failed to fetch latest design review result", "task_id", taskID, "error", err)
		return
	}
	if len(results) == 0 {
		return
	}

	findings := []pluginreview.Finding{}
	if strings.TrimSpace(results[0].FindingsJSON) != "" {
		if err := json.Unmarshal([]byte(results[0].FindingsJSON), &findings); err != nil {
			slog.Warn("failed to decode design review findings", "task_id", taskID, "review_result_id", results[0].ID, "error", err)
			findings = []pluginreview.Finding{}
		}
	}
	if findings == nil {
		findings = []pluginreview.Finding{}
	}
	receipt, decodeErr := pluginreview.DecodeStructuralDesignReceipt(results[0].EvidenceJSON)
	if decodeErr == nil && receipt.StructuralDesignReviewResult != nil {
		resp["review_scope"] = receipt.ReviewScope
		resp["review_method"] = receipt.ReviewMethod
		resp["checks_run"] = receipt.ChecksRun
		resp["check_results"] = receipt.CheckResults
		resp["content_evaluated"] = false
		resp["approval_required"] = true
		resp["status_transition"] = nil
		resp["summary"] = receipt.Summary
		resp["limitations"] = receipt.Limitations
	}
	resp["findings"] = pluginreview.WithFindingRecommendations(findings)
	resp["verdict"] = results[0].Verdict
	resp["findings_count"] = len(findings)
	if summary := strings.TrimSpace(results[0].Content); summary != "" {
		resp["summary"] = summary
	}
}

func designResultMap(design *model.Design) map[string]any {
	resp := map[string]any{
		"id":         design.ID,
		"task_id":    design.TaskID,
		"content":    design.Content,
		"author":     design.Author,
		"status":     design.Status,
		"created_at": design.CreatedAt,
		"updated_at": design.UpdatedAt,
	}
	if design.ReviewedAt != nil {
		resp["reviewed_at"] = design.ReviewedAt
	}
	return resp
}

// emptyDesignSectionsError is the AC7 message. It covers BOTH states in which a
// design call ends up with no content:
//
//   - the caller supplied nothing at all, and
//   - the caller supplied sections that were all blank once MCP tool-call
//     framing was stripped, so assembly produced nothing.
//
// Both used to surface as some form of "content is required" — the single most
// misleading thing to tell a caller who has just supplied six content sections,
// and the message that made this defect hard to diagnose from the
// outside. This names what was expected instead.
func emptyDesignSectionsError() error {
	return invalidParams(
		"design content is required, and none survived assembly. Supply at least one "+
			"non-empty section from: %s. (A section counts as empty if it is blank once MCP "+
			"tool-call framing is stripped.)",
		strings.Join(shareddesigns.CanonicalSections(), ", "),
	)
}

// designSharedError translates an error from the shared designs handler into
// this plugin's wire error.
//
// This translation is REQUIRED, not cosmetic. The adapter deliberately converts
// internal/model sentinels into the shared package's own sentinels via
// sharedadapter.WrapModelErr, which wraps ONLY the shared sentinel and flattens
// the original to a string -- so errors.Is(err, model.ErrConflict) is FALSE by
// the time the error reaches this handler, and the plugin's mapError falls
// through to INTERNAL. Without this, routing create/store through the shared
// handler silently downgraded a duplicate-design CONFLICT to an opaque
// "internal error processing design". Caught by the e2e CLI suite, not by any
// unit test, which is why TestDesignDuplicateTaskStillReportsConflict exists.
//
// The content-shape rejections additionally get the section-naming message.
// Anything not carrying a shared sentinel (a transition-gate refusal raised by
// DesignService.Create inside CreateFunc, already a *ProtocolError) passes
// through untouched so its own code and message survive.
func designSharedError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, shareddesigns.ErrInvalid):
		if strings.Contains(err.Error(), "content is required") {
			return emptyDesignSectionsError()
		}
		return invalidParams("%s", err.Error())
	case errors.Is(err, shareddesigns.ErrConflict):
		return &ProtocolError{Code: "CONFLICT", Message: fmt.Sprintf("design conflict: %v", err)}
	case errors.Is(err, shareddesigns.ErrNotFound):
		return &ProtocolError{Code: "NOT_FOUND", Message: "design not found"}
	case errors.Is(err, shareddesigns.ErrForbidden):
		return &ProtocolError{Code: "FORBIDDEN", Message: fmt.Sprintf("design forbidden: %v", err)}
	default:
		return err
	}
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
