package storage

import (
	"context"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

// ReleaseReviewStore is the narrow port for per-reviewer release review
// attempts and their taskless result rows. It is intentionally not part of
// Store: only the composable release-review producer depends on it.
//
//   - AdmitReleaseReviewAttempt opens an attempt with no bound scope.
//   - BindReleaseReviewAttemptScope resolves the scope exactly once by
//     compare-and-swap, storing the canonical request JSON beside its digest;
//     a second bind refuses and a request that does not hash to the digest is
//     refused.
//   - FinalizeReleaseReviewAttempt appends one taskless review_results row and
//     links it atomically, exactly once; an earlier verdict is never
//     overwritten.
//   - LatestReleaseReviewAttempt returns the highest-sequence attempt for a
//     release and slot, including an unfinished one.
//   - FindCompletedReleaseReviewResult returns the result linked to the latest
//     attempt for a release, slot and input digest. It returns nil when a newer
//     admission blocks older rows or the digest differs.
//   - AcquireReleaseProducerLock serializes local producers for one release; it
//     fails closed when no cross-process lock is available. The returned
//     function releases the lock and is always non-nil on success.
type ReleaseReviewStore interface {
	AdmitReleaseReviewAttempt(ctx context.Context, p model.AdmitReleaseReviewAttempt) (*model.ReleaseReviewAttempt, error)
	BindReleaseReviewAttemptScope(ctx context.Context, attemptID string, requestJSON []byte, requestSHA256 string) (*model.ReleaseReviewAttempt, error)
	FinalizeReleaseReviewAttempt(ctx context.Context, p model.FinalizeReleaseReviewAttempt) (*model.ReviewResult, error)
	LatestReleaseReviewAttempt(ctx context.Context, releaseID, slot string) (*model.ReleaseReviewAttempt, error)
	FindCompletedReleaseReviewResult(ctx context.Context, releaseID, slot, inputDigest string) (*model.ReviewResult, error)
	AcquireReleaseProducerLock(ctx context.Context, releaseID string) (func(), error)
}

// ReleaseReviewDecisionWriter records the accepted deploy-time release review
// decision. It is transaction-only and implemented by the SQLite transaction
// store alone, like ReleaseCodeDeferralAuditWriter: the deploy path must write
// the row in the same transaction as the status change, so an aborted deploy
// leaves no decision and a failed decision leaves the release undeployed. The
// writer stamps DecidedAt from at and the store assigns Sequence.
type ReleaseReviewDecisionWriter interface {
	AppendReleaseReviewDecision(ctx context.Context, decision releasecode.ReleaseReviewDecision, at time.Time) error
}
