package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func registerLandAdmission(r *Registry, p *weftlocal.Plugin) {
	r.Register("storage", wire.MethodLandAdmit, bridgeHandlerErrors(func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		req, err := wire.DecodeLandAdmitRequest(raw)
		if err != nil {
			return nil, err
		}
		_, operator := localOperatorPrincipal()
		root, err := filepath.EvalSymlinks(p.DaemonCapabilities().ProjectRoot())
		if !operator || err != nil || root != req.Scope.Project {
			return nil, wire.Error(transport.ProtocolCodeUnauthorized, "landing admission requires the project operator")
		}
		result, err := admitLandReview(ctx, p, req)
		if err != nil {
			return nil, err
		}
		if result.Disposition == wire.LandAdmitted {
			// The receipt pins this policy decision to the exact admission request.
			result.AdmissionRef = "local-review:" + releasecode.Hash(raw)
		}
		return json.Marshal(result)
	}))
}

func admitLandReview(ctx context.Context, p *weftlocal.Plugin, req wire.LandAdmitRequest) (wire.LandAdmitResponse, error) {
	scope := req.RunEvidence.OwnerScope
	result := wire.LandAdmitResponse{
		Scope: req.Scope, ItemKey: req.ItemKey, Source: req.Source,
		EngineEvidenceRef: req.RunEvidence.ReceiptRef,
		Disposition:       wire.LandMissingReviewVerdict,
		Detail:            "review evidence: no applicable task code review receipt",
		NextStep:          "record a complete independent task code review for this repository, base and head, and submit its review result ID",
	}
	if scope == nil {
		result.Detail = "review evidence: this run has no task association and operator-custody review artifacts are unavailable"
		result.NextStep = "submit a task-backed run with an applicable stored code review"
		return result, nil
	}
	taskRef := scope.TaskRef
	result.OwnerSubject = taskRef
	pin, err := service.DecodeLandReviewPin(req.OwnerInput)
	if err != nil || req.RunEvidence.Stop != nil && pin == nil || pin != nil && (pin.TaskID != taskRef || pin.ReviewRef != req.ReviewRef) {
		result.Detail = "review evidence: owner input does not match the attached task and review"
		result.NextStep = "supply task_id and the same review_ref as the queue item"
		return result, nil
	}
	if pin == nil && len(req.OwnerInput) != 0 {
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := wire.DecodeClosed(req.OwnerInput, &input); err != nil || input.TaskID != taskRef {
			result.Detail = "review evidence: owner input does not match the task bound to the run"
			result.NextStep = "remove the owner input or supply the task bound to the run"
			return result, nil
		}
	}

	store := p.Store()
	attachment, err := localAdhocAttachmentScope(ctx, store, "weft-local", req.Scope.Project)
	if err != nil {
		return result, err
	}
	if scope.Attachment() != attachment {
		result.Detail = "review evidence: the run is bound to a different policy provider store"
		return result, nil
	}
	row, err := store.GetReviewResult(ctx, req.ReviewRef)
	if errors.Is(err, model.ErrNotFound) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if row.TaskID != taskRef || row.ReleaseID != "" || row.ReviewType != model.ReviewTypeCode {
		return result, nil
	}
	switch row.Verdict {
	case model.ReviewVerdictApproved, model.ReviewVerdictNeedsRevision, model.ReviewVerdictRejected:
	default:
		return result, nil
	}
	task, err := store.GetTask(ctx, taskRef)
	if errors.Is(err, model.ErrNotFound) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	var evidence releasecode.TaskEvidence
	if pin != nil {
		tasks := runtimeinit.NewRootTaskService(store, req.Scope.Project, false)
		evidence, err = service.TaskLandEvidence(ctx, store, tasks, req, *row)
	} else {
		evidence, err = releasecode.DecodeTaskEvidence(row.EvidenceJSON)
	}
	if err != nil || (pin == nil && evidence.Actor == req.RunEvidence.Actor) {
		return result, nil
	}
	if err := evidence.VerifyResult(ctx, task.ProjectID, req.Source.Repository, req.Source.BaseOID, req.Source.HeadOID); err != nil {
		if errors.Is(err, releasecode.ErrReviewRepositoryIdentityUnavailable) {
			result.Detail = "review evidence: reviewed repository identity is unavailable"
			result.NextStep = "record a new independent review from a reachable checkout of the result repository and submit its review result ID"
		} else {
			result.Detail = "review evidence: the receipt does not establish an independent, complete review of this result"
		}
		return result, nil
	}
	result.ReviewEvidenceRef = row.ID
	if row.Verdict == model.ReviewVerdictApproved {
		if stop := req.RunEvidence.Stop; stop != nil {
			result.Acceptance = &wire.LandAcceptance{ReviewRef: row.ID, Operation: req.RunEvidence.ReceiptRef, Reviewer: evidence.Actor, Kind: "human", ReviewedAt: timefmt.Format(row.ReviewedAt), Stop: *stop, Waived: []string{}}
		}
		result.Disposition, result.Detail, result.NextStep = wire.LandAdmitted, "", ""
	} else {
		result.Disposition = wire.LandReviewNotApproved
		result.Detail = "review evidence: the applicable code review verdict is " + row.Verdict
		result.NextStep = "address the review findings and submit the applicable approved review receipt"
	}
	return result, nil
}
