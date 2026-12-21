package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type TaskCodeAttestCommand struct {
	AcceptReviewStop bool
	CodeAttestCommand
	TaskID, StaticReviewID, RunID string
}
type TaskCodeAttestResult struct {
	Row        *model.ReviewResult
	Evidence   releasecode.TaskAttestationV1
	Idempotent bool
}

type taskReviewSnapshot struct {
	task     *model.Task
	static   model.ReviewResult
	evidence releasecode.TaskEvidence
	run      releasecode.TaskRun
	previous *model.ReviewResult
}

// loadTaskReview runs inside either snapshot. The only admissible pair is
// the named static row followed by at most one submission for that cycle.
func loadTaskReview(ctx context.Context, tx storage.Store, tasks *TaskService, root string, owner transport.CapabilityProvider, c TaskCodeAttestCommand) (*taskReviewSnapshot, error) {
	task, err := tx.GetTask(ctx, c.TaskID)
	if err != nil {
		return nil, err
	}
	row, err := tx.GetReviewResult(ctx, c.StaticReviewID)
	if errors.Is(err, model.ErrNotFound) {
		return nil, codeAttestRefusal("static_review_required", "supply the stored task code review ID", model.ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	if row.TaskID != task.ID || row.ReleaseID != "" || row.ReviewType != model.ReviewTypeCode {
		return nil, codeAttestRefusal("scope_mismatch", "review does not belong to this task", model.ErrInvalid)
	}
	e, err := releasecode.DecodeTaskEvidence(row.EvidenceJSON)
	if err != nil || e.Request == nil || e.Request.Version != 1 {
		return nil, codeAttestRefusal("task_review_scope_unknown", "Re-run weft code review --task-id <task> --base-ref <original-base> --guidance <summary> at the retained head and submit the new static review ID and input ID.", model.ErrConflict)
	}
	if c.InputID == "" {
		return nil, codeAttestRefusal("input_id_required", "input_id is required", model.ErrInvalid)
	}
	if err := checkCodeInput([]byte(row.EvidenceJSON), c.InputID, nil); err != nil {
		return nil, err
	}
	if e.Request.Owner != owner || owner.PluginID != "weft-local" || e.ID != owner.PluginID || e.Source != owner.DiscoverySource {
		return nil, codeAttestRefusal("owner_not_active", "review owner differs from the active review:code provider", model.ErrConflict)
	}
	if e.Validate(task.ProjectID, "") != nil || e.Request.TaskID != task.ID || e.Request.Repository == "" || e.Request.PolicyDigest == "" ||
		e.Evaluator != "static" || e.Actor != "evaluator/system" || e.EvaluatorVersion != "1" || e.PolicyVersion != "2" || e.Focus != "all" || strings.TrimSpace(e.Guidance) == "" ||
		row.Verdict != model.ReviewVerdictApproved {
		return nil, codeAttestRefusal("static_review_required", "require a complete passing static task review", model.ErrConflict)
	}
	for i, file := range e.Files {
		if e.Declared[i] != file.Path {
			return nil, codeAttestRefusal("roster_mismatch", "static file order differs", model.ErrConflict)
		}
	}
	pair, err := sqlite.TaskCodePair(ctx, tx, task.ID)
	if err != nil {
		return nil, err
	}
	snapshot := &taskReviewSnapshot{task: task, static: *row, evidence: e}
	switch {
	case len(pair) > 0 && pair[0].ID == row.ID:
	case len(pair) == 2 && pair[1].ID == row.ID:
		prior, err := releasecode.DecodeTaskAttestation(pair[0].EvidenceJSON)
		if err != nil || prior.Attestation.StaticReviewID != row.ID {
			return nil, staleTaskReview()
		}
		snapshot.previous = &pair[0]
	default:
		return nil, staleTaskReview()
	}
	snapshot.run, err = tasks.InTransaction(tx).taskReviewRun(ctx, root, task, c.RunID, e, c.AcceptReviewStop)
	return snapshot, err
}
func staleTaskReview() error {
	return codeAttestRefusal("stale_task_review", "use the latest passing static review for the current result", model.ErrConflict)
}

func checkTaskReviewer(c CodeAttestCommand, task model.Task, actor string) error {
	if sameReviewer(c.ReviewerID, actor) {
		return codeAttestRefusal("reviewer_is_run_actor", "the completing run actor cannot attest its own result", model.ErrForbidden)
	}
	for _, name := range []string{"evaluator/system", "static", c.Policy.Reviewers[0].ID} {
		if sameReviewer(c.ReviewerID, name) {
			return codeAttestRefusal("reviewer_is_static", "the static evaluator cannot attest", model.ErrForbidden)
		}
	}
	return checkCodeIndependence(c, []model.Task{task})
}

func taskReviewFindings(c CodeAttestCommand, e releasecode.TaskEvidence) (string, error) {
	findings := findingsAsEvidence(c.Findings)
	for _, f := range findings {
		_, known := review.SeverityCostOf(f.Severity)
		if !known || !slices.Contains(e.Declared, f.File) || f.Line < 0 || f.Message == "" || c.Disposition == releasecode.DispositionApproved && review.IsScopedBlockingSeverity(f.Severity) {
			return "", codeAttestRefusal("findings_invalid", "require a known severity, reviewed path and message, with no blocking approval findings", model.ErrInvalid)
		}
	}
	raw, err := json.Marshal(findings)
	return string(raw), err
}

// AttestTask verifies the immutable task request and result outside the
// writer, then rebinds the same completion and serializes verdicts under it.
func (s *ReleaseCodeAttestService) AttestTask(ctx context.Context, tasks *TaskService, root string, resolve func(string) (string, bool), cmd TaskCodeAttestCommand) (*TaskCodeAttestResult, error) {
	if s == nil || s.store == nil || tasks == nil || root == "" || resolve == nil {
		return nil, codeAttestRefusal("attest_storage_required", "task attestation needs the project and local store", model.ErrServiceUnavailable)
	}
	if strings.TrimSpace(cmd.TaskID) == "" || strings.TrimSpace(cmd.RunID) == "" || strings.TrimSpace(cmd.StaticReviewID) == "" || cmd.ProjectID != "" || cmd.ReleaseID != "" {
		return nil, codeAttestRefusal("scope_required", "supply task_id, run_id and static_review_id only for scope", model.ErrInvalid)
	}
	owner, err := codeAttestActiveProvider(ctx)
	if err != nil {
		return nil, codeAttestRefusal("review_owner_unavailable", err.Error(), model.ErrServiceUnavailable)
	}
	cmd.InputID = strings.TrimSpace(cmd.InputID)
	var snap *taskReviewSnapshot
	err = storage.ReadTx(ctx, s.store, func(tx storage.Store) error {
		var err error
		snap, err = loadTaskReview(ctx, tx, tasks, root, owner, cmd)
		return err
	})
	if err != nil {
		return nil, err
	}
	judgment, err := normalizeCodeJudgment(cmd.CodeAttestCommand)
	if err != nil {
		return nil, err
	}
	if cmd.AcceptReviewStop && (judgment.ReviewerKind != "human" || judgment.Disposition != releasecode.DispositionApproved) {
		return nil, codeAttestRefusal("human_acceptance_required", "only a human may manually approve a review stop", model.ErrForbidden)
	}
	e := snap.evidence
	allowed, ok := resolve(e.Root)
	if !ok || allowed != e.Root {
		return nil, codeAttestRefusal("root_not_allowed", "restore the allowed review checkout", model.ErrForbidden)
	}
	for _, dir := range []string{root, allowed} {
		common, err := executor.WorktreeCommonDirectory(ctx, dir)
		if err != nil || common != e.Request.Repository {
			return nil, codeAttestRefusal("repository_mismatch", "review and project must share the stored repository", model.ErrConflict)
		}
	}
	if err := checkTaskReviewRefs(ctx, e, snap.run); err != nil {
		return nil, err
	}
	policy, err := reviewchain.LoadPolicy(ctx, allowed, e.Commit)
	if err != nil {
		return nil, codeAttestRefusal("policy_unavailable", err.Error(), model.ErrConflict)
	}
	digest, err := policy.Digest()
	if err != nil || digest != e.Request.PolicyDigest {
		return nil, codeAttestRefusal("policy_mismatch", "review policy changed", model.ErrConflict)
	}
	if _, ok := codeAttestSpec(policy); !ok || len(policy.Reviewers) != 2 || policy.Reviewers[0].Kind != reviewchain.KindStatic {
		return nil, codeAttestRefusal("unsupported_policy", "task review supports only static followed by attest", model.ErrConflict)
	}
	judgment.Policy = policy
	if err := checkTaskReviewer(judgment, *snap.task, snap.run.Actor); err != nil {
		return nil, err
	}
	findings, err := taskReviewFindings(judgment, e)
	if err != nil {
		return nil, err
	}
	proof := releasecode.TaskAttestation{TaskRun: snap.run, StaticReviewID: snap.static.ID, StaticAttemptID: e.AttemptID, InputID: judgment.InputID, PolicyDigest: digest, ReviewerKind: judgment.ReviewerKind, Model: judgment.Model, SubmittedBy: judgment.ReviewerID, Verdict: judgment.Disposition, FindingsDigest: releasecode.Hash([]byte(findings))}
	e.AttemptID, err = model.GenerateID()
	if err != nil {
		return nil, err
	}
	e.Actor, e.Evaluator, e.Reason = judgment.ReviewerID, "independent", judgment.Summary
	if err := e.VerifyResult(ctx, snap.task.ProjectID, e.Request.Repository, e.Base, e.Commit); err != nil {
		return nil, codeAttestRefusal("result_mismatch", err.Error(), model.ErrConflict)
	}
	candidate := releasecode.TaskAttestationV1{Version: 1, Review: e, Attestation: proof}
	if cmd.AcceptReviewStop {
		candidate.Version = 2
	}
	var out *TaskCodeAttestResult
	err = s.store.WithTx(ctx, func(tx storage.Store) error {
		current, err := loadTaskReview(ctx, tx, tasks, root, owner, cmd)
		if err != nil {
			return err
		}
		if current.static.EvidenceJSON != snap.static.EvidenceJSON || current.run != snap.run || !current.task.UpdatedAt.Equal(snap.task.UpdatedAt) || current.task.ProjectID != snap.task.ProjectID {
			return staleTaskReview()
		}
		if err := checkTaskReviewRefs(ctx, e, current.run); err != nil {
			return err
		}
		out, err = writeTaskAttestation(ctx, tx, current, candidate, findings)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func writeTaskAttestation(ctx context.Context, tx storage.Store, snap *taskReviewSnapshot, candidate releasecode.TaskAttestationV1, findings string) (*TaskCodeAttestResult, error) {
	if prior := snap.previous; prior != nil {
		stored, err := releasecode.DecodeTaskAttestation(prior.EvidenceJSON)
		if err != nil || stored.Review.AttemptID == "" {
			return nil, staleTaskReview()
		}
		candidate.Review.AttemptID = stored.Review.AttemptID
		raw, err := json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if prior.Verdict != candidate.Attestation.Verdict || prior.FindingsJSON != findings || prior.EvidenceJSON != string(raw) {
			return nil, codeAttestRefusal("already_finalized", "a different verdict already exists for this static review", model.ErrConflict)
		}
		return &TaskCodeAttestResult{Row: prior, Evidence: stored, Idempotent: true}, nil
	}
	raw, err := json.Marshal(candidate)
	if err != nil {
		return nil, err
	}
	row, err := tx.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: snap.task.ID, ReviewType: model.ReviewTypeCode, Verdict: candidate.Attestation.Verdict, AgentName: candidate.Review.Actor, EvidenceJSON: string(raw), FindingsJSON: findings})
	if err != nil {
		return nil, err
	}
	return &TaskCodeAttestResult{Row: row, Evidence: candidate}, nil
}
