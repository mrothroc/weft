package weftlocal

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
)

func (p *Plugin) reviewTaskCode(ctx context.Context, req codeReviewParams) (HandlerResult, error) {
	invalid := func(message string) (HandlerResult, error) {
		return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: message}
	}
	if req.ProjectID != "" || req.ReleaseID != "" || req.BaseRef == "" {
		return invalid("task review requires task_id and base_ref, without project_id or release_id")
	}
	root := p.projectRootResolved
	if req.Root != "" {
		var allowed bool
		root, allowed = p.reviewRootResolvedIfAllowed(req.Root)
		if !filepath.IsAbs(req.Root) || !allowed {
			return invalid("task review root must be an absolute allowed checkout")
		}
	}
	if root == "" {
		return invalid("task review needs an allowed checkout")
	}
	task, err := p.store.GetTask(ctx, req.TaskID)
	if err != nil {
		return HandlerResult{}, err
	}
	head, err := releasecode.Head(ctx, root)
	if err != nil {
		return invalid(err.Error())
	}
	attempt, err := model.GenerateID()
	if err != nil {
		return HandlerResult{}, err
	}
	e, files, err := releasecode.BuildTaskEvidence(ctx, root, req.BaseRef, head, task.ProjectID, attempt)
	if err != nil {
		return invalid(err.Error())
	}
	evaluation, err := codegate.NewStaticGate().EvaluateComplete(ctx, codegate.CodeInput{Files: files, Focus: "all"})
	if err != nil {
		return HandlerResult{}, err
	}
	if err := evaluation.Validate(len(files)); err != nil {
		return HandlerResult{}, err
	}
	for i := range e.Files {
		e.Files[i].ApplicableChecks = evaluation.Applicable[i]
		e.Files[i].CompletedChecks = evaluation.Completed[i]
	}
	e.Score = review.Score(evaluation.Findings, codegate.CodeDimensions)
	disposition := codegate.ScopedDisposition(evaluation.Findings, e.Score)
	verdict := strings.ToLower(disposition)
	e.Provider = releasecode.Provider{ID: "weft-local", Source: "bundled", Evaluator: "static", EvaluatorVersion: "1", PolicyVersion: "2"}
	e.Actor, e.Complete = "evaluator/system", true
	e.Reason = "completed static checks of the base-to-head result"
	e.Guidance, e.Focus = req.Guidance, "all"
	var diagnostic string
	snapshot, ctxErr := transport.RuntimeContextFromContext(ctx)
	if ctxErr != nil {
		diagnostic = ctxErr.Error()
	} else {
		recipient, err := releasecode.ReviewRecipient(ctx)
		if err != nil || recipient.PluginID != "weft-local" {
			return invalid("task review must use the active weft-local review:code provider")
		}
		e.Source = recipient.DiscoverySource
		if verdict == model.ReviewVerdictApproved {
			request, err := taskReviewRequest(ctx, root, head, task.ID, snapshot.Capabilities["review:code"][0])
			if err != nil {
				diagnostic = err.Error()
			} else {
				e.Request = request
			}
		}
	}
	head, err = releasecode.Head(ctx, root)
	if err != nil || head != e.Commit {
		return invalid("review HEAD changed before recording the verdict")
	}
	if err := e.Validate(task.ProjectID, ""); err != nil {
		return invalid(err.Error())
	}
	row, err := p.recordTaskCodeReview(ctx, task.ID, e, verdict, evaluation.Findings)
	if err != nil {
		return HandlerResult{}, err
	}
	response := map[string]any{
		"status": row.Verdict, "disposition": disposition, "review_result_id": row.ID,
		"findings": evaluation.Findings, "review_kind": e.Evaluator,
	}
	if e.Request != nil {
		response["input_id"] = releasecode.Hash([]byte(row.EvidenceJSON))
		response["project_id"], response["repository"] = e.ProjectID, e.Request.Repository
		response["base"], response["head"], response["files"] = e.Base, e.Commit, e.Files
	} else if diagnostic != "" {
		response["attestation_unavailable"] = diagnostic
	}
	newStructuralReviewReport(evaluation.CheckResults, codeReviewLimitation, structuralPolicySummary("The result files", disposition)).addTo(response)
	if req.Async {
		return result(wrapAsyncReview("code_review", response)), nil
	}
	return result(response), nil
}

func (p *Plugin) recordTaskCodeReview(ctx context.Context, taskID string, e releasecode.TaskEvidence, verdict string, findings []review.Finding) (*model.ReviewResult, error) {
	evidence, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	if findings == nil {
		findings = []review.Finding{}
	}
	raw, err := json.Marshal(findings)
	if err != nil {
		return nil, err
	}
	return p.store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID: taskID, ReviewType: model.ReviewTypeCode, Verdict: verdict, AgentName: e.Actor,
		EvidenceJSON: string(evidence), FindingsJSON: string(raw), Score: e.Score,
	})
}
func taskReviewRequest(ctx context.Context, root, head, task string, owner transport.CapabilityProvider) (*releasecode.TaskRequest, error) {
	repository, err := executor.WorktreeCommonDirectory(ctx, root)
	if err != nil {
		return nil, err
	}
	policy, err := reviewchain.LoadPolicy(ctx, root, head)
	if err != nil {
		return nil, err
	}
	digest, err := policy.Digest()
	if err != nil {
		return nil, err
	}
	return &releasecode.TaskRequest{Version: 1, TaskID: task, Repository: repository, Owner: owner, PolicyDigest: digest}, nil
}
