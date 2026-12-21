package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type LandReviewPin struct {
	TaskID    string `json:"task_id"`
	ReviewRef string `json:"review_ref"`
}

// DecodeLandReviewPin leaves absent and task-only inputs to the legacy
// decoder. Even a null review_ref selects the closed, pinned contract.
func DecodeLandReviewPin(raw json.RawMessage) (*LandReviewPin, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for key := range fields {
		if !strings.EqualFold(key, "review_ref") {
			continue
		}
		var pin LandReviewPin
		if key != "review_ref" || len(fields) != 2 || fields["task_id"] == nil ||
			wire.DecodeClosed(raw, &pin) != nil || strings.TrimSpace(pin.TaskID) == "" || strings.TrimSpace(pin.ReviewRef) == "" {
			return nil, errors.New("require task_id and review_ref")
		}
		return &pin, nil
	}
	return nil, nil
}

var errLandProof = errors.New("independent review does not match the completed task result")

// Check the immutable pair at both boundaries. Only admission selects the
// current pair. Settlement must use the pinned pair even after another review.
func landJudgment(row, static model.ReviewResult, proof releasecode.TaskAttestationV1, source wire.GitLandSource) (CodeAttestCommand, error) {
	a, e := proof.Attestation, proof.Review
	prior, err := releasecode.DecodeTaskEvidence(static.EvidenceJSON)
	if err != nil || prior.Request == nil || prior.Evaluator != "static" || prior.Actor != "evaluator/system" ||
		static.ID != a.StaticReviewID || static.Verdict != model.ReviewVerdictApproved || static.TaskID != row.TaskID || static.ReleaseID != "" || static.ReviewType != model.ReviewTypeCode ||
		row.TaskID != e.Request.TaskID || row.ReleaseID != "" || row.ReviewType != model.ReviewTypeCode || row.Verdict != a.Verdict ||
		a.Ref != source.Ref || e.Base != source.BaseOID || e.Commit != source.HeadOID || e.Request.Repository != source.Repository ||
		a.InputID != releasecode.Hash([]byte(static.EvidenceJSON)) || a.PolicyDigest != e.Request.PolicyDigest ||
		a.StaticAttemptID != prior.AttemptID || e.AttemptID == "" || e.AttemptID == prior.AttemptID ||
		a.FindingsDigest != releasecode.Hash([]byte(row.FindingsJSON)) {
		return CodeAttestCommand{}, errLandProof
	}
	prior.AttemptID, prior.Actor, prior.Evaluator, prior.Reason = e.AttemptID, a.SubmittedBy, "independent", e.Reason
	if !reflect.DeepEqual(prior, e) {
		return CodeAttestCommand{}, errLandProof
	}
	var findings []review.Finding
	if err := wire.DecodeClosed([]byte(row.FindingsJSON), &findings); err != nil {
		return CodeAttestCommand{}, err
	}
	c, err := normalizeCodeJudgment(CodeAttestCommand{
		InputID: a.InputID, ReviewerID: e.Actor, ReviewerKind: a.ReviewerKind, Model: a.Model,
		Disposition: a.Verdict, Findings: findings, Summary: e.Reason,
	})
	if err != nil {
		return c, err
	}
	canonical, err := taskReviewFindings(c, e)
	if err != nil || canonical != row.FindingsJSON || c.ReviewerID != e.Actor || c.Model != a.Model || c.ReviewerKind != a.ReviewerKind || c.Disposition != row.Verdict || c.Summary != e.Reason {
		return c, errLandProof
	}
	return c, nil
}

// Admission can happen after the reviewer switches branches. Read only the
// committed policy and compare its digest with the one checked at issuance.
func landReviewPolicy(ctx context.Context, source wire.GitLandSource) (reviewchain.Policy, error) {
	entry, err := releasecode.Git(ctx, source.Repository, 4096, "--literal-pathspecs", "ls-tree", "-z", source.HeadOID, "--", reviewchain.PolicyPath)
	if err != nil {
		return reviewchain.Policy{}, err
	}
	if len(entry) == 0 {
		return reviewchain.DefaultPolicy(), nil
	}
	blob, err := releasecode.Blob(ctx, source.Repository, source.HeadOID, reviewchain.PolicyPath)
	if err != nil {
		return reviewchain.Policy{}, err
	}
	return reviewchain.ParsePolicy(blob)
}

// TaskLandEvidence rechecks issuance against the host's independently supplied
// run evidence. The caller still verifies the complete Git roster.
func TaskLandEvidence(ctx context.Context, store storage.Store, tasks *TaskService, req wire.LandAdmitRequest, row model.ReviewResult) (releasecode.TaskEvidence, error) {
	proof, err := releasecode.DecodeTaskAttestation(row.EvidenceJSON)
	if err != nil {
		return releasecode.TaskEvidence{}, err
	}
	a, run := proof.Attestation, req.RunEvidence
	if (proof.Version == 2) != (run.Stop != nil) || run.Stop != nil && (a.Reason != run.Stop.Reason || a.Gate != run.Stop.Gate || a.ReviewerKind != "human" || row.ReviewedAt.IsZero()) {
		return releasecode.TaskEvidence{}, errLandProof
	}
	if run.OwnerScope == nil || a.Scope != *run.OwnerScope || a.RunID != run.RunID || a.Attempt != run.Attempt || a.Actor != run.Actor || a.OperationID != run.ReceiptRef {
		return releasecode.TaskEvidence{}, errLandProof
	}
	owner, err := codeAttestActiveProvider(ctx)
	if err != nil {
		return releasecode.TaskEvidence{}, err
	}
	var snap *taskReviewSnapshot
	cmd := TaskCodeAttestCommand{
		AcceptReviewStop: run.Stop != nil, TaskID: row.TaskID, StaticReviewID: a.StaticReviewID, RunID: run.RunID,
		CodeAttestCommand: CodeAttestCommand{InputID: a.InputID},
	}
	err = storage.ReadTx(ctx, store, func(tx storage.Store) error {
		var err error
		snap, err = loadTaskReview(ctx, tx, tasks, req.Scope.Project, owner, cmd)
		return err
	})
	if err != nil {
		return releasecode.TaskEvidence{}, err
	}
	if snap.previous == nil || snap.previous.ID != row.ID || snap.previous.EvidenceJSON != row.EvidenceJSON ||
		snap.previous.FindingsJSON != row.FindingsJSON || snap.previous.Verdict != row.Verdict || snap.run != a.TaskRun {
		return releasecode.TaskEvidence{}, errLandProof
	}
	c, err := landJudgment(row, snap.static, proof, req.Source)
	if err != nil {
		return releasecode.TaskEvidence{}, err
	}
	c.Policy, err = landReviewPolicy(ctx, req.Source)
	if err != nil {
		return releasecode.TaskEvidence{}, err
	}
	digest, err := c.Policy.Digest()
	if _, ok := codeAttestSpec(c.Policy); err != nil || digest != a.PolicyDigest || !ok || len(c.Policy.Reviewers) != 2 || c.Policy.Reviewers[0].Kind != reviewchain.KindStatic {
		return releasecode.TaskEvidence{}, errLandProof
	}
	if err := checkTaskReviewer(c, *snap.task, run.Actor); err != nil {
		return releasecode.TaskEvidence{}, err
	}
	return proof.Review, nil
}
