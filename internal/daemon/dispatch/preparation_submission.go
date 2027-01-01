package dispatch

import (
	"context"
	"errors"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// expiredSubmission may abandon only a journal-proven unused admission. A
// concurrent or earlier submission can own the same run, even if this caller
// never reached the provider. SealUnused serializes that decision with intent.
func (s *Service) expiredSubmission(ctx context.Context, r admissionstore.Record, request EnqueueRequest, cause error, q TaskEnqueuer) (SubmissionDisposition, EnqueueRequest, error) {
	if err := s.checkAdmissionBinding(); err != nil {
		return SubmissionUnknown, request, err
	}
	cleanup, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	state, readErr := s.journal().ReadSubmission(cleanup, r)
	if readErr != nil {
		return SubmissionUnknown, request, errors.Join(cause, readErr)
	}
	if state.Provider != nil {
		if state.RefusalDigest != "" {
			return SubmissionRejected, request, ErrAdmissionRejected
		}
		return s.expiredProviderSubmission(cleanup, r, request, q, cause)
	}
	return SubmissionUnknown, request, errors.Join(cause, ErrOccurrenceNeedsRecovery)
}
