package weftlocal

import (
	"context"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// LatestReleaseReviewAttempts is a direct forward to the resolved store. The
// read is a required part of storage.ReleaseStore, so there is no type
// assertion and no "store lacks the read" branch: a resolved store always
// answers it, and a read error is returned for the caller to refuse on.
func (l *lazyStore) LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.LatestReleaseReviewAttempts(ctx, releaseID)
}
