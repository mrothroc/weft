package weftlocal

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

type taskCodeAttestParams struct {
	AcceptReviewStop bool            `json:"accept_review_stop"`
	Action           string          `json:"action"`
	TaskID           string          `json:"task_id"`
	StaticReviewID   string          `json:"static_review_id"`
	InputID          string          `json:"input_id"`
	RunID            string          `json:"run_id"`
	ReviewerID       string          `json:"reviewer_id"`
	ReviewerKind     string          `json:"reviewer_kind"`
	Model            string          `json:"model"`
	Disposition      string          `json:"disposition"`
	Summary          string          `json:"summary"`
	Findings         json.RawMessage `json:"findings,omitempty"`
}

func (p *Plugin) codeAttestTask(ctx context.Context, req taskCodeAttestParams) (HandlerResult, error) {
	judgment := service.CodeAttestCommand{
		InputID: req.InputID, ReviewerID: req.ReviewerID, ReviewerKind: req.ReviewerKind,
		Model: req.Model, Disposition: req.Disposition, Summary: req.Summary,
	}
	if req.Findings != nil {
		findings, err := decodeAttestationFindings(req.Findings)
		if err != nil {
			return HandlerResult{}, err
		}
		// The design decoder also knows design-only targeting fields. They
		// cannot change the task or provenance of a code finding.
		var entries []map[string]json.RawMessage
		if err := json.Unmarshal(req.Findings, &entries); err != nil {
			return HandlerResult{}, err
		}
		for _, entry := range entries {
			for _, key := range []string{"source", "action_class", "task_id"} {
				if _, ok := entry[key]; ok {
					return HandlerResult{}, attestationInputError("findings_invalid", "code findings cannot specify "+key)
				}
			}
		}
		judgment.Findings = findings
	}
	cmd := service.TaskCodeAttestCommand{AcceptReviewStop: req.AcceptReviewStop, CodeAttestCommand: judgment, TaskID: req.TaskID, StaticReviewID: req.StaticReviewID, RunID: req.RunID}
	out, err := service.NewReleaseCodeAttestService(p.store).AttestTask(ctx, p.services.entity.Tasks, p.projectRootResolved, p.reviewRootResolvedIfAllowed, cmd)
	if err != nil {
		var refusal *service.CodeAttestationRefusal
		if !errors.As(err, &refusal) {
			return HandlerResult{}, err
		}
		code := "CONFLICT"
		switch {
		case errors.Is(err, model.ErrInvalid):
			code = "INVALID_PARAMS"
		case errors.Is(err, model.ErrForbidden):
			code = "FORBIDDEN"
		case errors.Is(err, model.ErrNotFound):
			code = "NOT_FOUND"
		case errors.Is(err, model.ErrServiceUnavailable):
			code = "UNAVAILABLE"
		}
		return HandlerResult{}, &ProtocolError{Code: code, Message: refusal.Error(), Details: map[string]any{"rule": refusal.Rule}}
	}
	e, a := out.Evidence.Review, out.Evidence.Attestation
	return result(map[string]any{
		"task_id": out.Row.TaskID, "review_result_id": out.Row.ID, "static_review_id": a.StaticReviewID, "input_id": a.InputID,
		"run_id": a.RunID, "attempt": a.Attempt, "project_id": e.ProjectID, "repository": e.Request.Repository,
		"base": e.Base, "head": e.Commit, "files": e.Files, "verdict": out.Row.Verdict, "reviewer_id": e.Actor,
		"reviewer_kind": a.ReviewerKind, "reviewed_at": timefmt.Format(out.Row.ReviewedAt), "idempotent": out.Idempotent,
	}), nil
}
