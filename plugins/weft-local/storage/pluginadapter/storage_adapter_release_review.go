package pluginadapter

import (
	"context"
	"errors"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.ReleaseReviewStore = (*StorageAdapter)(nil)

// ErrReleaseReviewUnavailable refuses the per-reviewer release review port on
// the cross-process storage route: the wire protocol has no attempt entity, and
// silently degrading to latest-result reads would lose provenance.
var ErrReleaseReviewUnavailable = errors.New("release review attempts are unavailable through plugin storage routing")

func (s *StorageAdapter) AdmitReleaseReviewAttempt(context.Context, model.AdmitReleaseReviewAttempt) (*model.ReleaseReviewAttempt, error) {
	return nil, ErrReleaseReviewUnavailable
}

func (s *StorageAdapter) BindReleaseReviewAttemptScope(context.Context, string, []byte, string) (*model.ReleaseReviewAttempt, error) {
	return nil, ErrReleaseReviewUnavailable
}

func (s *StorageAdapter) FinalizeReleaseReviewAttempt(context.Context, model.FinalizeReleaseReviewAttempt) (*model.ReviewResult, error) {
	return nil, ErrReleaseReviewUnavailable
}

func (s *StorageAdapter) LatestReleaseReviewAttempt(context.Context, string, string) (*model.ReleaseReviewAttempt, error) {
	return nil, ErrReleaseReviewUnavailable
}

func (s *StorageAdapter) FindCompletedReleaseReviewResult(context.Context, string, string, string) (*model.ReviewResult, error) {
	return nil, ErrReleaseReviewUnavailable
}

func (s *StorageAdapter) AcquireReleaseProducerLock(context.Context, string) (func(), error) {
	return nil, ErrReleaseReviewUnavailable
}
