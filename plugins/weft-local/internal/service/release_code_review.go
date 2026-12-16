package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type ReleaseCodeReviewService struct{ store storage.Store }

func NewReleaseCodeReviewService(store storage.Store) *ReleaseCodeReviewService {
	return &ReleaseCodeReviewService{store: store}
}
func validateCodeScope(ctx context.Context, store storage.Store, project, release string) error {
	if project == "" || release == "" {
		return errors.New("project_id and release_id are both required")
	}
	if _, err := store.GetProject(ctx, project); err != nil {
		return err
	}
	r, err := store.GetRelease(ctx, release)
	if err != nil {
		return err
	}
	if r.ProjectID != project || r.Status != "in_progress" {
		return errors.New("release must belong to project and be in_progress, not archived")
	}
	return nil
}
func (s *ReleaseCodeReviewService) BeginReleaseCodeReview(ctx context.Context, e releasecode.Evidence) (*model.ReviewResult, error) {
	if e.Version != releasecode.Version1 {
		return nil, errors.New("unsupported evidence version")
	}
	if err := e.Provider.Validate(); err != nil {
		return nil, err
	}
	attempt, err := model.GenerateID()
	if err != nil {
		return nil, err
	}
	if e.Actor == "" {
		e.Actor = "evaluator/system"
	}
	e.AttemptID = attempt
	e.Complete = false
	e.Files = nil
	e.Commit = ""
	e.Root = ""
	e.Reason = "evaluation not completed"
	e.Score = 0
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	var row *model.ReviewResult
	err = s.store.WithTx(ctx, func(tx storage.Store) error {
		if err := validateCodeScope(ctx, tx, e.ProjectID, e.ReleaseID); err != nil {
			return err
		}
		var err error
		row, err = tx.CreateReviewResult(ctx, model.CreateReviewResult{ReleaseID: e.ReleaseID, ReviewType: model.ReviewTypeCode, Verdict: model.ReviewVerdictEscalate, FindingsJSON: "[]", EvidenceJSON: string(raw)})
		return err
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}
func (s *ReleaseCodeReviewService) CompleteReleaseCodeReview(ctx context.Context, e releasecode.Evidence, verdict, findings, sourceSHA string) (*model.ReviewResult, error) {
	if verdict != model.ReviewVerdictApproved && verdict != model.ReviewVerdictNeedsRevision && verdict != model.ReviewVerdictRejected {
		return nil, errors.New("invalid terminal code review verdict")
	}
	var findingArray []json.RawMessage
	if err := json.Unmarshal([]byte(findings), &findingArray); err != nil || findingArray == nil {
		return nil, errors.New("invalid review findings JSON")
	}
	var row *model.ReviewResult
	err := s.store.WithTx(ctx, func(tx storage.Store) error {
		if err := validateCodeScope(ctx, tx, e.ProjectID, e.ReleaseID); err != nil {
			return err
		}
		latest, err := tx.GetLatestReviewResult(ctx, e.ReleaseID, model.ReviewTypeCode)
		if err != nil {
			return err
		}
		if latest == nil {
			return errors.New("missing review admission")
		}
		admitted, err := releasecode.Decode(latest.EvidenceJSON)
		if err != nil {
			return err
		}
		if latest.Verdict != model.ReviewVerdictEscalate || admitted.Complete || admitted.AttemptID != e.AttemptID {
			return errors.New("review attempt superseded or already finalized")
		}
		if !reflect.DeepEqual(admitted.Declared, e.Declared) || admitted.ProjectID != e.ProjectID || admitted.ReleaseID != e.ReleaseID || admitted.Version != e.Version {
			return errors.New("review scope or roster changed")
		}
		if e.Reason == "" {
			e.Reason = "provider declares a complete evaluation of declared files"
		}
		e.Provider = admitted.Provider
		e.Guidance = admitted.Guidance
		e.Focus = admitted.Focus
		e.Actor = admitted.Actor
		if err := e.Validate(e.ProjectID, e.ReleaseID); err != nil {
			return err
		}
		release, err := tx.GetRelease(ctx, e.ReleaseID)
		if err != nil {
			return err
		}
		target, err := gates.ResolveTargetRepo(release.Labels, e.Root)
		if err != nil {
			return err
		}
		if target.Status != gates.ResolutionResolved {
			return errors.New(gates.ReleaseCodeReviewTargetRefusal(e.ReleaseID, target))
		}
		if len(target.Roots) != 1 || target.Roots[0] != e.Root {
			return errors.New("review evidence root does not match release target")
		}
		if err := e.VerifyCommit(ctx); err != nil {
			return err
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		row, err = tx.CreateReviewResult(ctx, model.CreateReviewResult{ReleaseID: e.ReleaseID, ReviewType: model.ReviewTypeCode, Verdict: verdict, FindingsJSON: findings, EvidenceJSON: string(raw), SourceSHA: sourceSHA})
		if err != nil {
			return fmt.Errorf("publish review evidence: %w", err)
		}
		if sourceSHA != "" {
			_, err = tx.UpdateRelease(ctx, e.ReleaseID, model.UpdateRelease{SourceSHA: &sourceSHA})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}
