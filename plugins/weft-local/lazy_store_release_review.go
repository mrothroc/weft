package weftlocal

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// LatestReleaseReviewAttempts exposes the latest attempt per reviewer slot to
// the releases get view. A resolved store that does not implement the read
// (for example the absent-store reader) reports it unavailable rather than
// empty, so the view can tell "no reviews" from "reviews could not be read".
// It follows lazyAttestationReadPort's typed refusal.
func (l *lazyStore) LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	reader, ok := s.(releaseReviewAttemptsReader)
	if !ok {
		return nil, fmt.Errorf("release review attempt listing is unavailable on this store: %w", model.ErrServiceUnavailable)
	}
	return reader.LatestReleaseReviewAttempts(ctx, releaseID)
}
